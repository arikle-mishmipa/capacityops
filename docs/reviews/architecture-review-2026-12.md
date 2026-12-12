# CapacityOps architecture review, gap analysis and improvement plan

> **Public, sanitized edition.** Details of the review author's local workstation (other local clusters, memory measurements, local paths) were removed. Findings, IDs and recommendations are unchanged. The owner's decisions on this review are recorded in [architecture §9](../architecture.md#9-key-decisions) (D10–D20) and [PROJECT_STATUS.md](../../PROJECT_STATUS.md).

Date: 2026-12-13 · Repository state reviewed: `main` at `d7d513b` (clean, equal to `origin/main`) · Type: review only. No code, cluster or Git changes were made.

## 0. How to read this document

**Evidence base.** Everything here was checked against:

- the repository: code, CRDs, Makefile, tests, lab, docs and Git history;
- the Phase 1 experiment data (`docs/experiments/phase1`, E1–E14);
- the Flagger v1.45.0 source (read-only clone of the pinned tag);
- the Kubernetes library sources in the Go module cache: `k8s.io/apiserver` v0.37.0, `k8s.io/client-go` v0.37.0, `controller-runtime` v0.25.0;
- a read-only inspection of the local development environment (details not published).

**Evidence tags**

| Tag | Meaning |
|---|---|
| **[verified-code]** | checked in source |
| **[measured]** | observed in Phase 1 experiments |
| **[repo]** | read in this repository |
| **[UNVERIFIED]** | reasoning or external knowledge not yet confirmed here; each one is listed in §20 with the test that would settle it |

**Identifiers.** Existing project IDs are preserved: risks **R1–R9**, decisions **D1–D9**, experiments **E1–E14** (all in `docs/architecture.md` and `docs/experiments/phase1`). The repository has **no GitHub issues**, so there are no issue numbers to preserve. The brief's **CAP-xx** and **Txx** IDs are used as temporary review references. New findings from this review are **F-01…F-22**.

---

## 1. Executive summary

**Where CapacityOps stands.** Two of eight phases are complete. What exists:

- a CRD contract (two CRDs, schema-tested in envtest);
- an architecture document;
- a reproducible Kind lab that measured the problem with Flagger alone.

**No operator logic exists.** The only controller is the unmodified Kubebuilder stub (`internal/controller/releaserequest_controller.go`). `internal/capacity`, `internal/reservation` and `internal/integrations/flagger` are empty. None of the original 21 acceptance tests, and none of T01–T25, has been executed. CapacityOps cannot protect anything today.

**The problem is real and well characterised.** Phase 1 measured, with Flagger 1.45.0 alone:

- partial Green deployments;
- a production-HPA/rollout **deadlock** (E3b);
- failed promotions that leave Green running and production half-updated (E10).

It also showed that the `confirm-rollout` gate really does execute before Green consumes quota (E4).

**Most significant architectural risks**

1. **Reservations are bookkeeping only (CAP-23, Critical).** A reservation in a CRD reserves nothing. Inside a namespace, only `ResourceQuota` admission enforces capacity. The current design admits this but has no enforcement answer. Anything outside CapacityOps-managed releases (HPA scale-out beyond protected headroom, CronJobs, manual deploys) can consume approved capacity, and promotion (which happens minutes after approval) is exposed for the whole analysis window.
2. **Concurrency correctness rests on leader election, which has no fencing (F-03, Critical).** client-go states it "does not guarantee that only one client is acting as a leader" [verified-code]. Approvals are spread across many ReleaseRequest objects, so no single compare-and-swap point exists, and two deciders can double-book.
3. **Approval is not bound to what gets deployed (F-04, F-05, Critical).** `spec.replicas`, `spec.baseline` and `spec.strategy` stay mutable after approval. The revision is free text and is never tied to a pod-template hash.
4. **Recovery paths are undefined (F-10, F-11, F-12, High).**
   - `skipAnalysis` does not bypass the gate [verified-code], so during a CapacityOps outage the only break-glass is editing the Canary.
   - Using `confirm-promotion` as a lever can hold Green indefinitely if CapacityOps is down.
   - After a failed promotion, reverting Git to the last good revision may *not* restore the primary [UNVERIFIED, from Flagger's "manual rollback" rule].
5. **Conservative defaults may make the product unusable (F-08, High).** HPA headroom defaults to `MaxReplicas`, and D9 also reserves Green at its HPA `maxReplicas`. Together they reserve two worst cases and will often block every release.
6. **No local capacity for Kind testing right now (F-19).** The development machine's container runtime is shared with other projects and had too little free memory for a Kind lab at review time.

**Is the architecture suitable for continued development?** Yes, with targeted redesign rather than a rewrite. These parts are sound and evidence-backed:

- the gate location (integration pre-consumption hooks, not pod admission);
- the two-CRD model;
- the pure calculation engine;
- the demand model (D9's promotion term is a tight upper bound, not just a conservative one, see §8.2).

Three things need redesign before implementation:

- the concurrency primitive (a ledger with compare-and-swap);
- the binding between approval and the candidate's pod template;
- the reservation-enforcement story (a quota-backed option).

**What must be fixed first (Phase A, small)**

- Two test-harness safety defects. F-01: the scaffolded e2e suite can run against the default kube context and the unrelated `kind` cluster. F-02: the lab guard accepts *any* local Kind cluster.
- The CRD contract defects F-04 to F-07.
- Recording the open user decisions.

**What should be deferred**

- the Namespace Guard admission webhook (replace it with native ValidatingAdmissionPolicy guardrails plus optional quota-backed reservations);
- native-Deployment and Argo Rollouts integrations (Argo Rollouts is out of scope in the original brief);
- physical node and cloud capacity;
- dashboards (excluded by the original brief).

**Recommended first implementation phase: Phase B, the capacity engine.** It is pure Go with no cluster and no Docker. It includes CRD contract corrections and an envtest admission-parity suite against the real `ResourceQuota` and `LimitRanger` admission plugins (envtest disables only `ServiceAccount` [verified-code]). It needs no local Kind capacity and unblocks everything else.

---

## 2. Current implementation status

| Area | Status | Evidence |
|---|---|---|
| Repo, CI (build, lint, unit and envtest), toolchain pins | ✅ done | `.github/workflows/{test,lint}.yml`; runs green on `d7d513b` |
| CRD types `CapacityPolicy`, `ReleaseRequest` (v1alpha1) | ✅ schema only, with defects F-04 to F-08 | `api/v1alpha1/*_types.go`; 7 envtest specs |
| ReleaseRequest controller | ❌ stub | `releaserequest_controller.go` `Reconcile` returns nil |
| CapacityPolicy controller | ❌ none | no file |
| Capacity engine `internal/capacity` | ❌ empty (`.gitkeep`) | [repo] |
| Reservation/admission `internal/reservation` | ❌ empty | [repo] |
| Flagger adapter `internal/integrations/flagger` | ❌ empty | [repo] |
| Gate HTTP endpoint | ❌ none; `cmd/main.go` has only the Kubebuilder TLS webhook server (9443) and metrics | `cmd/main.go:62-112` |
| RBAC | scaffold only: RR create/get/update and status | `config/rbac/role.yaml` |
| Helm chart, Dockerfile, image CI | chart ❌ (`charts/capacityops/.gitkeep`); scaffold Dockerfile (distroless, non-root) | [repo] |
| e2e tests | scaffold, **unsafe** (F-01), not run in CI | `tests/e2e/*` |
| Kind lab and Phase 1 experiments | ✅ E1–E14, `verify.py` 37/37 on a fresh cluster + 5/5 E14 | `docs/experiments/phase1` |
| Architecture doc | ✅, corrected by Phase 1 | `docs/architecture.md` §3–§10 |
| GKE (Terraform) | ❌ not started (`lab/gke/.gitkeep`) | [repo] |

---

## 3. Existing architecture and component ownership

### 3.1 Intended components (`docs/architecture.md` §2)

Flagger `confirm-rollout` → gate adapter → per-namespace serialized admission → pure engine. Decisions and reservations are persisted in ReleaseRequest status. The leader is the only decider.

### 3.2 Field ownership in a Flux + Flagger + HPA namespace (CAP-29, CAP-30)

| Object / field | Owner (writer) | CapacityOps access | Conflict risk |
|---|---|---|---|
| target Deployment `spec.template` | Flux (Git) | read | none |
| target Deployment `spec.replicas` | Flagger (scale 0↔N), target HPA while Green runs | read | **if Git sets it, Flux fights Flagger and bypasses the gate (E8d)** |
| `<target>-primary` Deployment (all of it) | Flagger (copies the full PodSpec on promotion) | read | none |
| primary `spec.replicas` | primary HPA (generated by Flagger) | read | none |
| target HPA | Flux | read | none |
| primary HPA | Flagger | read | none |
| Canary `spec` / `status` | Flux / Flagger | read; webhook URLs live in Canary spec (Git) | none |
| ResourceQuota, LimitRange | platform team via Git | **read only, never write** (original brief) | none |
| CapacityPolicy spec / status | platform team / CapacityOps | status write | none |
| ReleaseRequest spec / status | CapacityOps (Flagger path) or CI/users (manual path) / CapacityOps | full | spec mutability (F-04) |
| Placeholder pods (only if quota-backed reservations are adopted, §8.4) | CapacityOps | create/delete | Flux prunes only objects it applied, so no conflict [UNVERIFIED for Flux prune scoping] |

**Principle (keep it):** CapacityOps never writes a field another controller owns. Its only levers are HTTP responses to Flagger hooks (and, if adopted, its own placeholder pods). This is what keeps it out of reconciler fights and consistent with GitOps (CAP-30, CAP-33).

---

## 4. Verified issues and technical gaps (review findings)

| ID | Sev. | Finding | Evidence |
|---|---|---|---|
| F-01 | **High (safety)** | The scaffolded e2e suite runs `kubectl` with no `--context` and defaults to the Kind cluster named `kind`. Run with `go test -tags=e2e ./tests/e2e` (outside `make`), it uses the **default kubeconfig's current context** (which may be any non-lab cluster), creates namespaces, installs cert-manager from the internet and loads images into whatever Kind cluster is named `kind`. | `tests/utils/utils.go:22-23,124-133`; `tests/e2e/e2e_test.go:43-81`; `tests/e2e/e2e_suite_test.go:41-93`; `Makefile:8` only protects `make` targets |
| F-02 | **Medium (safety)** | `lab/kind/lib.sh` `guard()` accepts any `https://127.0.0.1:*` API server. Every other local Kind cluster is also `127.0.0.1`. Isolation depends only on the lab kubeconfig file not being altered. | `lab/kind/lib.sh:25-32`; other local Kind clusters exist |
| F-03 | **Critical** | D2 (single leader decides) is not a correctness guarantee: client-go leader election has **no fencing**. Decisions are written to *many* RR objects, so no single compare-and-swap catches a second decider. | `client-go@v0.37.0/tools/leaderelection/leaderelection.go:19-20` [verified-code]; controller-runtime lease 15s, renew 10s [verified-code] |
| F-04 | **High** | The RR CEL rule makes only `target` and `revision` immutable. `replicas`, `baseline`, `strategy` and `flagger` can change **after approval**, although the type comment says "immutable once created except for Cancel". | `api/v1alpha1/releaserequest_types.go` (XValidation on `ReleaseRequestSpec`) |
| F-05 | **Critical** | `spec.revision` is free text ("Flagger checksum, image tag, git SHA"), and `FlaggerReference.Checksum` is documented as "identifying the revision". Both contradict D8 (the checksum is the *previous* revision, E1). No field binds an approval to the candidate's pod-template hash and resource vector (CAP-26, CAP-28). | `releaserequest_types.go`; `docs/architecture.md` D8; E1, E4, E9 |
| F-06 | Medium | The `ReleasePhase.IsTerminal` comment says "no reservation is held", contradicting revised §4/§6 ("terminal releases hold until their pods are gone", R2). It is a trap for implementers. | `releaserequest_types.go` |
| F-07 | Medium | `status.estimatedSurge` and `CapacityPolicy.spec.surge` ("rolling-update surge") describe the obsolete Phase 0 model. D9 replaced surge with `S = N_p × P_new`. | types vs `architecture.md` §5.2 |
| F-08 | **High** | The default `hpaHeadroom.mode: MaxReplicas`, combined with D9's Green `N_g = maxReplicas`, reserves two worst cases. With typical HPAs (`max` ≫ `current`) most releases will queue forever. This is unmeasured but follows directly from the formula. | `capacitypolicy_types.go` default; `architecture.md` §5.2, §5.3 |
| F-09 | Medium | `ephemeral-storage` is missing from `ResourceValidation` and from the formulas (CAP-10), and LimitRange **min/max/maxLimitRequestRatio** rejections are not modelled (§5.1 covers only defaults). | types; `architecture.md` §5.1, §5.5 |
| F-10 | **High** | No break-glass defined. `skipAnalysis` is evaluated *after* the gate, so it cannot bypass `confirm-rollout`. During a CapacityOps outage, recovery releases are held until someone removes the webhook from the Canary (in Git). | Flagger `scheduler.go:323` (gate) vs `:364` (skip) [verified-code]; E11 |
| F-11 | **High** | `confirm-promotion` (proposed lever, E14b) adds an outage mode. If CapacityOps is unreachable, the Canary stays in `WaitingPromotion` with Green running and holding quota. With webhook-only analysis nothing times it out, so it can recreate the E3b starvation. | E14b (hold measured); code path `scheduler.go:619-707` [verified-code]; outage itself [UNVERIFIED] |
| F-12 | **High** | Recovery after a failed promotion is undefined and possibly broken. Flagger skips a rollout when the new target hash equals `lastPromotedSpec` ("manual rollback" rule), and after a failed promotion `lastPromotedSpec` is still the old good spec. So a Git revert may leave the partly rolled primary in place. | `pkg/canary/spec.go` `hasSpecChanged` [verified-code]; end-to-end effect [UNVERIFIED] |
| F-13 | Medium | PriorityClass-scoped quotas cannot separate Green from production in Flagger Blue/Green: promotion copies the **whole PodSpec** (including `priorityClassName`) to the primary (answers CAP-41). | Flagger `deployment_controller.go:389` `getPrimaryDeploymentTemplateSpec` [verified-code] |
| F-14 | Medium | D6 (overlapping policies → `Unsupported`) silently blocks *all* releases in a namespace in enforce mode when two selectors overlap. A namespace label naming exactly one policy is simpler and cannot overlap. | `architecture.md` §5.5, D6 |
| F-15 | Medium | Architecture §8 promises a separate gate port plus NetworkPolicy. Only the Kubebuilder TLS admission-webhook server exists. HTTP vs TLS for the Flagger gate (and its certificate management) is unspecified. Whether the empty webhook server starts without certificates is [UNVERIFIED]. | `cmd/main.go:62-112`; `architecture.md` §8 |
| F-16 | Medium | Audit mode is documented as "never blocks", but with the gate webhook configured it blocks during outages (R4, E11). The fix (audit without a gate) is proposed but not decided. | `architecture.md` §7; PROJECT_STATUS "Decisions awaiting the user" |
| F-17 | Medium (process) | Three Phase 1 decisions are unanswered (D9 conservatism, audit without gate, abort of mid-rollout revisions). A decision about environment-specific notes that remain in public Git history is **not recorded in PROJECT_STATUS.md**. | `PROJECT_STATUS.md` |
| F-18 | Low (process) | Lab drift: lab state changed after the Phase 1 teardown (cluster recreated, two experiments rerun into the untracked `lab/kind/out`). Origin unverified; nothing harmful; left untouched. | local inspection |
| F-19 | High (planning) | No local headroom for Kind: the development machine's container runtime is shared with other projects and was close to its memory limit. | local measurement (not published) |
| F-20 | Medium | Version skew: lab Kind node 1.34, other target clusters on newer versions, envtest 1.37, client libraries 0.37. The test matrix should fix its target versions. | `versions.env` |
| F-21 | Low | Flagger docs vs code: `rollback` hooks are documented for `Waiting` but cannot run there (the gate returns early). They **can** run in `WaitingPromotion`. | `scheduler.go:323,368-372` [verified-code]; E14 |
| F-22 | Low | Scaffold leftovers (`config/prometheus`, cert-manager patches, `tests/e2e` metrics test) are unrelated to the product and invite accidental use. | `config/`, `tests/` |

---

## 5. Previously resolved issues

| Where | Issue | Resolution |
|---|---|---|
| Phase 0 | Non-pointer `metav1.Duration` defeated CRD defaults | pointer types + `default={}`; envtest spec |
| Phase 0 | golangci-lint 2.13.1 failed under Go 1.27 | v2.15.0 (D7) |
| Phase 1 | Gate `checksum` assumed to be the release identity | D8: hash the template ourselves (E1, E4, E9) |
| Phase 1 | Promotion modelled as `maxSurge` | D9: `S = N_p × P_new` (E1, E4, E8b, E10d) |
| Phase 1 | Green size assumed equal to production | corrected `ScaleFromZero` rules (E8, E13) |
| Phase 1 | Reservation released on phase change | release only when release pods are gone (R2, E10) |
| Phase 1 | Lab tooling defects (watch parser, E7 exit, E12 double revision) | fixed and rerun |
| Phase 1 | Makefile targets used the current kube context | `export KUBECONFIG` to the lab file (but see F-01 for `go test`) |
| Phase 1 | Environment-specific notes in `CLAUDE.md` | moved to a git-ignored local file; history not rewritten (owner decision, F-17) |

---

## 6. Answers to the architecture questions

**Q1. Where should the capacity gate execute?**
At integration pre-consumption hooks, never in production pod admission.

- **Candidate gate:** Flagger `confirm-rollout`. It runs before `ScaleFromZero` [verified-code], Green stays at 0 while refused (E4), and approval-to-pod-creation took about 100 ms (E4 timeline).
- **Promotion gate:** `confirm-promotion` re-checks `S` before the primary rolls. A refusal holds without creating any pod (E14b), but it needs a bounded hold (F-11).
- A pod-admission webhook would put CapacityOps in the path of production HPA scale-out and recovery, which conflicts with CAP-39.
- Native Deployments have no pre-consumption hook. Gating them would need admission on Deployment updates; deferred (§7.4).

**Q2. What is the authoritative source of capacity information?**

- **Limits:** `ResourceQuota.spec.hard`.
- **Consumption:** `ResourceQuota.status.used`. The quota admission plugin charges it **synchronously** at admission with optimistic-concurrency retries (`apiserver@v0.37.0/.../resourcequota/controller.go:228-331` [verified-code]); the quota controller recalculates downwards asynchronously (about 3 s after deletions, E9). It therefore never under-reports at admission time, only over-reports briefly after deletions, which is the safe direction.
- **Attribution:** pod specs (which pods belong to which release).
- **Reservations:** CapacityOps' own ledger (§8.2).
- Never metrics or utilisation.

**Q3. How do we prevent time-of-check vs time-of-use races?**

1. Serialize decisions through one compare-and-swap point (§8.2), not leader election alone (F-03).
2. Candidate window: about 100 ms between approval and Green pod creation (measured). This is acceptable.
3. Promotion window: the whole analysis (`interval × iterations`, often 10+ minutes). Mitigate by re-checking at `confirm-promotion`, and optionally by holding `S` physically with quota-backed placeholders (§8.4).
4. The remaining windows are listed in §8.5. They are reduced, not eliminated.

**Q4. How do we enforce reservations against workloads that don't participate?**
Only `ResourceQuota` enforces anything. The options:

- **(a) Detection only.** A `CapacityConflict` condition plus alerts. Honest, but weak.
- **(b) Quota-backed reservations.** CapacityOps-owned placeholder pods with `schedulingGates` consume quota, so admission itself refuses other consumers. This is the only native enforcement, and it needs pod create/delete RBAC (a privilege change, needs approval) [UNVERIFIED: gated pods are charged by quota and ignored by Cluster Autoscaler; spike S2].
- **(c) A Namespace Guard admission webhook.** It sits on the production path, has its own races between parallel admissions, and needs owner-chain lookups. Not recommended (§7.3).

Recommendation: (a) by default, (b) as an opt-in policy after spike S2.

**Q5. Can production HPA headroom be protected without modifying the HPA?**

- **Against managed releases:** yes. Subtract `H` before approving; no HPA change needed.
- **Against everything else:** no, not without enforcement. Placeholder pods cannot protect headroom: they would consume it and starve the HPA themselves.
- **Strong native protection:** structural. Give production its own namespace or quota budget. That is an organisational choice; CapacityOps can only recommend and report it.

**Q6. Can existing Kubernetes mechanisms do parts more reliably?** Yes. Prefer these:

| Mechanism | Use | Limit |
|---|---|---|
| ResourceQuota | the only enforced counter; basis of quota-backed reservations | cannot distinguish Green from primary pods (no label scopes) |
| LimitRange | defaults the engine must mirror | can also *reject* pods (F-09) |
| **ValidatingAdmissionPolicy (CEL, in the API server, GA since 1.30)** | static guardrails with **no CapacityOps availability dependency**: e.g. deny `replicas` 0→N on managed targets except by Flagger's service account (closes E8d); restrict who may set overrides | cannot read quota or RR status [verified by API design; specific policies UNVERIFIED until tested] |
| Pod scheduling gates | quota-holding placeholders that never schedule | [UNVERIFIED] S2 |
| PriorityClass, scoped quotas | scheduler preemption; separate *production vs batch*, not Green vs primary | F-13 |
| Flagger hooks | `confirm-rollout` (gate), `confirm-promotion` (hold), `rollback` (abort, in `Progressing` and `WaitingPromotion`) | F-10, F-11, F-21 |

**Q7. How do we keep CapacityOps from becoming an availability risk?**

1. Never sit in production pod admission or write user workloads.
2. Every lever affects **new releases only**.
3. Define break-glass: remove the gate from the Canary via Git, or an authorised RR override (§11) (F-10).
4. Use a bounded `confirm-promotion` hold (`promotionHoldTimeout`) that answers `rollback` = abort. Document that an outage during `WaitingPromotion` holds Green (F-11), and make confirm-promotion opt-in.
5. Run two replicas with a PDB so the gate survives node drains.
6. If quota-backed reservations are adopted, **production-first yield**: release placeholders immediately when a production ReplicaSet reports `FailedCreate … exceeded quota`.

**Q8. What happens when a reservation expires while the deployment is running?**
It must not. `approvalTTL` applies only before `Deploying`. Once Green pods exist, the reservation lives until the release's pods are gone (R2). A deployment stuck in `Deploying` longer than `deployingStallAfter` gets a `Stalled` condition, an event and an alert. If the policy allows, CapacityOps aborts through the `rollback` hook (possible only in `Progressing` and `WaitingPromotion`). It never silently releases the reservation.

**Q9. What happens when Flux introduces a new revision during promotion?**

- **During `Progressing` or `WaitingPromotion`:** Flagger restarts analysis with **no** new gate call, and the target rolls Green to the new template immediately (E7). CapacityOps must detect it by watching the template, re-evaluate, and if it no longer fits, abort through `rollback` (pending decision 3).
- **During `Promoting` or `Finalising`:** Flagger does not check for revision changes in those phases [verified-code: `hasCanaryRevisionChanged`], but the target Deployment still rolls Green to the newer template, adding demand at peak. The new revision is gated after `Succeeded`. The demand spike is [UNVERIFIED]; needs T13b.

**Q10. Which guarantees can CapacityOps realistically provide?** See §9.3. In short:

- **Guaranteed (given preconditions):** Green is not scaled before approval; CapacityOps-managed releases do not double-book each other.
- **Best effort:** everything involving unmanaged consumers, promotion-time capacity (unless quota-backed) and HPA growth beyond the protected headroom.
- **Not provided:** node capacity, cloud capacity.

**Q11. How do we stay compatible with other deployment strategies?**
Define an integration interface:

- `Identify(candidate) → templateHash`
- `DemandProfile(stages)`
- `GatePoints` (pre-candidate, pre-promotion, abort)
- `Observe(stage, done, failed)`

Flagger Blue/Green comes first. Flagger canary with traffic shifting has the same demand shape but needs an ingress or mesh, so test it later. Native Deployments have no pre-consumption hook, so they are audit-only until an admission-based gate is justified. Argo Rollouts is explicitly out of scope in the original brief; keep only the interface.

**Q12. Are the current CRDs and controllers sufficient?**
Two CRDs are sufficient, and the original brief requires exactly two. They need changes (§11): immutable spec, a computed candidate identity, stage-based demand, a ledger for compare-and-swap, reservation ownership, override and stall fields, and a namespace-to-policy binding. Controllers: split into a policy/ledger controller, a release controller, the gate adapter and a quota observer, all sharing one admission service.

---

## 7. Recommended architecture: alternatives and trade-offs

### 7.1 Gate placement

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| **A. Integration hooks** (Flagger confirm-rollout / confirm-promotion / rollback) | pre-consumption (E4); no production admission path; Flagger retries natively, no HTTP held open | only managed releases; bypasses E7, E8d; outage holds releases | **Keep (D1)** |
| B. Pod admission webhook | covers everything | production path, races between parallel admissions, latency, recovery risk | reject |
| C. Deployment-update admission webhook | covers native Deployments | fights GitOps (Flux apply rejected until approved), webhook availability | defer |
| D. ValidatingAdmissionPolicy guardrails | in the API server, no availability risk | static rules only | **add** (closes E8d) |

### 7.2 Concurrency primitive (CAP-14, 16, 22, 25)

| Option | Correct under split-brain? | Cost | Verdict |
|---|---|---|---|
| L0. Leader-only + mutex + uncached reads (current D2) | **no** (F-03) | lowest | insufficient alone |
| **L1. Ledger in `CapacityPolicy.status`**: one compare-and-swap per decision, then mirror into RR status | yes (resourceVersion conflict) | serialises all namespaces of a policy; status size bounded by *active* reservations | **recommended**: stays within two CRDs, no new RBAC |
| L2. Per-namespace `coordination.k8s.io` Lease or ConfigMap holding the ledger | yes, finer-grained | create/update RBAC on Leases/ConfigMaps in every governed namespace | fallback if L1 contention appears |
| L3. Separate ledger CRD | yes | violates "exactly two CRDs" | no |

Keep L0 (leader-only decisions) as the performance and simplicity layer. **L1 is the correctness layer.**

### 7.3 Reservation enforcement (CAP-23)

| Option | Enforced? | Production risk | Privileges | Verdict |
|---|---|---|---|---|
| R-a. Logical + `CapacityConflict` detection | no | none | read-only | **default** |
| R-b. **Quota-backed placeholders** (gated pods mirroring candidate demand, owned by the RR) | **yes, by ResourceQuota** | could block HPA beyond `H`; needs production-first yield | pods create/delete in governed namespaces (**needs approval**) | **opt-in, after spike S2** |
| R-c. Namespace Guard webhook | partly (parallel-admission races) | high | webhook, owner lookups | defer, probably never |

### 7.4 Operating modes (section F of the brief)

| | Audit | Release Guard (today's `enforce`) | Namespace Guard |
|---|---|---|---|
| Mechanism | watch Canary, Deployment, Quota; **no gate webhook** (fixes R4/F-16) | gate hooks + ledger (+ optional quota-backed holds) | Release Guard + VAP guardrails + quota-backed holds + detection |
| Can block | nothing | new managed releases only | managed releases; selected unsafe changes via VAP |
| Guarantees | none; risk reports | §9.3 "guaranteed" rows | Release Guard plus enforcement of reserved candidate capacity |
| Not guaranteed | n/a | unmanaged consumers, node capacity | HPA growth beyond `H`, node capacity |
| CapacityOps down | no effect | managed releases held (break-glass F-10); production unaffected | same; VAP keeps working (in the API server) |
| Recommendation | implement | implement | **redefine as above; do not build a pod-admission webhook** |

### 7.5 Demand-policy trade-offs (CAP-11)

Options for production HPA headroom `H`:

| Mode | Protects | Release availability | Utilisation |
|---|---|---|---|
| None | nothing | highest | highest |
| **NextScaleStep** (proposed default) | one default HPA scale-up step: `max(100% of current, 4 pods)` capped at `maxReplicas` [Kubernetes documented HPA default behaviour; UNVERIFIED here] | good | good |
| Percent(p) | `ceil(current × p%)` | tunable | tunable |
| Replicas(n) | n extra pods | tunable | tunable |
| MaxReplicas | full scale-out | often blocks all releases (F-08) | lowest |

Recommendations:

- Policy default **NextScaleStep**, with a per-HPA annotation override (e.g. `MaxReplicas` for critical services).
- For Green growth, reserve Flagger's initial size (`ScaleFromZero` rules) plus the *same* headroom mode, instead of `maxReplicas`. In kubernetes-provider Blue/Green, Green gets no production traffic (NopRouter [verified-code]; apex Service selects the primary [UNVERIFIED by experiment]); E13's growth came from artificial load.
- Detect any Green growth beyond the reservation (`CapacityConflict`).
- This **revises D9's `N_g`** but keeps D9's `S` (§8.2).

---

## 8. Reservation and enforcement design

### 8.1 Model

- **Ledger (authoritative):** `CapacityPolicy.status.ledger[namespace] = {sequence, reservations[{rrUID, stage, resources, holds}]}`. Updated only by compare-and-swap on the policy's resourceVersion.
- **ReleaseRequest status (mirror and explanation):** `reservation`, `stages[]`, `candidate`, conditions. If the ledger and an RR disagree, the ledger wins, and the RR is repaired on reconcile.
- **Decision transaction:**
  1. Read the ledger (live).
  2. Read quotas, LimitRanges, workloads and pods (live, uncached).
  3. Compute the fit.
  4. Compare-and-swap the ledger. On conflict, retry from step 1.
  5. Patch the RR status.
  6. Return HTTP 200 to Flagger only after step 4 succeeds.

  A crash between steps 4 and 5 is repaired from the ledger. A crash before step 4 leaves no reservation.
- **Ownership (CAP-18):** reservation owner = RR UID. The RR has an ownerReference to the Canary (or target Deployment) with no blocking, plus a finalizer `capacityops.io/reservation` that removes the ledger entry and any placeholders.
- **Outstanding amount (no double count, CAP-05):** `max(0, stageDemand − consumed)`, where `consumed` counts only **non-terminating** pods of the release matching the approved template hash. Terminating pods are already in `Used`.

### 8.2 Demand by stage (CAP-04, CAP-12)

Notation:

- `N_p`: live primary replicas
- `N_g0`: Flagger's initial Green size
- `H(·)`: headroom function (§7.5)
- `P`: per-pod effective demand (§5.1 of `architecture.md`, plus ephemeral storage and LimitRange rejection checks)

| Stage | Flagger phase | Additional demand reserved |
|---|---|---|
| Preparation | gate refusing (`Waiting`) | 0 (only queued) |
| Candidate creation | approval → Green up | `G = N_g0 × P_new` |
| Validation | `Progressing` | `G + H_green` (Green HPA growth allowance) |
| Promotion | `confirm-promotion` → `Promoting` | `G + S`, with `S = N_p × P_new` |
| Cleanup | `Finalising` → `Succeeded` | `G + S` until pods are gone, then 0 |
| Rollback (analysis failure) | `Failed` | ≤ `G`, released as Green pods disappear |
| Failed promotion | `Failed`, Green running (E10) | `G + consumed S`, held until Green is gone or a recovery release supersedes it |

**Why `S = N_p × P_new` is a tight upper bound, not just conservative.**

- The Deployment controller caps *non-terminating* pods at `N_p + maxSurge`, and the new ReplicaSet at `N_p`.
- Old pods count against quota until their grace period ends.
- The worst instant is therefore all `N_p` old pods still terminating plus `N_p` new pods: exactly `S` above baseline.
- The measured peaks match this (E1, E4, E8b, E10d).
- Making it smaller requires knowing the termination timing, which CapacityOps cannot control.

### 8.3 Lifecycle of an approval (CAP-17, 20, 26, 28)

- **Binding:** approval = (RR UID, `candidate.templateHash`, resource vector, stage). Every gate call recomputes the target's template hash. A mismatch with the approved hash means no 200, the RR becomes `Superseded`, and a new RR is created.
- **Re-check:** while `Approved` and not yet `Deploying`, every gate call re-evaluates with the RR's own reservation excluded. If it no longer fits, the RR returns to `Queued` (R1).
- **Expiry:** `approvalTTL` applies only before `Deploying`. After that the reservation is tied to pods (Q8).
- **Abandonment (CAP-20, CAP-47):**
  - Canary or target deleted → finalizer path.
  - No gate call and no release pods for `approvalTTL` → `Expired`.
  - Ledger entries with no RR → removed by the policy controller after a grace period.

### 8.4 Quota-backed reservations (optional, spike S2)

- **Mechanism:** for each reservation, CapacityOps creates placeholder pods in the release namespace. Each has a `schedulingGates` entry that is never removed, `resources` equal to the candidate's *effective* per-pod demand (requests and limits), owner = RR, `restartPolicy: Never`, and an image that never runs. A gated pod is never scheduled, but it is charged by quota [UNVERIFIED].
- **Handover:** at a gate call:
  1. Delete the placeholders for the stage with grace 0.
  2. Wait until `status.used` drops (quota controller, about 3 s in E9).
  3. Answer 200 on the **next** gate call.
- **Residual window:** from the quota release to Flagger's next poll, at most one `interval`. If it were skipped, Green creates would race the still-charged placeholders and could trigger ReplicaSet backoff (R8).
- **Production-first yield:** when a production ReplicaSet reports `exceeded quota`, delete placeholders immediately, raise `CapacityConflict` and emit an alert.
- **Costs:** pod create/delete RBAC in governed namespaces (approval needed); LimitRange may mutate or reject placeholders (must mirror effective values); extra objects; operator bugs could hold quota (mitigated by owner GC and a finalizer).
- **Spike acceptance:**
  - gated pods are charged by quota and never scheduled;
  - Cluster Autoscaler does not scale for them (GKE phase only);
  - the handover causes no Green `FailedCreate`;
  - an unmanaged pod is rejected while the reservation holds;
  - production yield happens within 15 s.

### 8.5 Remaining race windows (honest list)

| Window | Duration | Who can steal | Mitigation |
|---|---|---|---|
| Approval → Green pod creation | ~100 ms (E4) | any creator | accept |
| Placeholder release → next gate poll (R-b only) | ≤ 1 `interval` | any creator | short Canary `interval` during gating; detection |
| Approval → promotion (logical mode) | `interval × iterations` | anyone | confirm-promotion re-check (hold); R-b holds `S` |
| Quota `status.used` lag after deletions | ~3 s (E9) | none (over-reports) | safe direction |
| Leader handover | ≤ 15 s lease | none (ledger compare-and-swap) | 503 during handover; Flagger retries |
| Bypasses: Git `replicas` (E8d), mid-rollout revision (E7), Canary without gate, unmanaged Deployments | unbounded | release authors | VAP guardrail (E8d); template watch + abort (E7); audit reports for unmanaged workloads |

---

## 9. Deployment lifecycle state machine

### 9.1 ReleaseRequest

```mermaid
stateDiagram-v2
  [*] --> Requested
  Requested --> Queued: does not fit / concurrency / unknown (release guard)
  Requested --> Approved: fits (ledger CAS ok) or audit
  Queued --> Approved: re-evaluation fits (FIFO + aging)
  Queued --> Failed: queueTimeout
  Approved --> Queued: re-check at gate no longer fits
  Approved --> Expired: approvalTTL, no Green pods
  Approved --> Deploying: Green pods of approved hash observed
  Deploying --> Promoting: confirm-promotion approved (S fits)
  Deploying --> Deploying: promotion held (bounded)
  Deploying --> Failed: Canary Failed / aborted (rollback hook)
  Promoting --> Completed: Canary Succeeded
  Promoting --> Failed: failed promotion (Green may remain)
  Requested --> Superseded: template hash changed
  Queued --> Superseded
  Approved --> Superseded
  Deploying --> Superseded: new revision mid-rollout (abort policy)
  Requested --> Cancelled
  Queued --> Cancelled
  Approved --> Cancelled
  Completed --> [*]
  Failed --> [*]
  Expired --> [*]
  Cancelled --> [*]
  Superseded --> [*]
```

`Promoting` is a new phase. Terminal phases keep the condition `ReservationReleased=False` until the release's pods are gone. This replaces "terminal means no reservation" (F-06).

### 9.2 Mapping to Flagger (Blue/Green, kubernetes provider)

| Flagger phase / hook | CapacityOps action |
|---|---|
| `Waiting`, confirm-rollout | admit, or 403 with reason; never 200 without a ledger CAS |
| `Progressing` | Deploying; watch Green growth; `rollback` hook = abort if superseded, unfit or stalled (policy) |
| confirm-promotion | re-check `S`; hold (403) at most `promotionHoldTimeout`, then abort via `rollback` |
| `Promoting` / `Finalising` | hold `G + S`; watch for revision changes (T13b) |
| `Succeeded` | Completed; release as pods drain |
| `Failed` | Failed; hold until Green is gone; flag `FailedPromotion` if the primary is mixed (E10) |

### 9.3 Guarantees

| Statement | Class | Preconditions |
|---|---|---|
| Green is not scaled up before a CapacityOps approval | **guaranteed** (enforced by Flagger, E4) | gate configured; target has no `replicas` in Git (VAP-enforceable); no revision change mid-rollout |
| Managed releases never receive approval against the same capacity | **guaranteed** | ledger compare-and-swap (L1) |
| A release that fits at approval completes promotion without quota refusals | best effort; **guaranteed with R-b** within the handover window | no unmanaged consumers beyond `H` |
| Production HPA can grow by `H` during a release | guaranteed **against managed releases only** | `H` policy |
| Pods are schedulable on nodes | **not provided** (E12) | — |
| A CapacityOps outage never affects running production | guaranteed by design | no pod admission webhook |
| A CapacityOps outage never blocks recovery | **not guaranteed**; break-glass needed | F-10, F-11 |

---

## 10. Consolidated improvement backlog

Status key:

- ❌ not started
- 📐 designed (docs only)
- 🔬 problem measured
- ⚠️ designed but flawed or contradicted

Priority: **C**ritical / **H**igh / **M**edium / **L**ow.

### A. Production capacity protection

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 01 partial Green | E2 | 🔬📐 | E2: 2 of 3 Green pods, quota full | C | 08, 14, 25 | gate + fit of `G` | T04: 0 Green pods created while it doesn't fit |
| 02 protect HPA | E3, R-none | 🔬📐 | E3b deadlock | C | 11 | subtract `H` before approval | T05, T06 |
| 03 detect quota before deploy | §5.4 | 📐 | — | C | 08, 09 | engine fit per quota | T02, T03 |
| 04 promotion capacity | R7, D9, E10 | 🔬📐 | E10b/c failed promotions | C | 12, 17 | reserve `G+S`; confirm-promotion re-check; R-b optional | T11 |
| 05 terminating pods | R3, E1 | 🔬📐 | E1 peak | H | 08 | outstanding = demand − non-terminating consumed | T17 |
| 06 failed-promotion leftovers | R2, E10 | 🔬 | E10: Green runs after Failed | H | 18 | hold until pods are gone; `FailedPromotion` condition | T12 |
| 07 rollback capacity | F-12 | ❌ | F-12 | H | 31 | experiment first; recovery-release policy | T14 |

### B. Calculation engine

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 08 request/limit semantics | §5.1 | 📐 | — | C | — | pure `PodDemand()` with LimitRange defaulting and rejection | unit tests + envtest admission parity (T22) |
| 09 multiple quotas | §5.4 | 📐 | — | H | 08 | per-quota fit; min available | T16 |
| 10 resource dimensions | F-09 | ⚠️ | ephemeral storage missing | H | 08 | add ephemeral storage, extended resources → Unsupported | unit tests |
| 11 HPA headroom policy | D9, F-08 | ⚠️ | default MaxReplicas | H | — | NextScaleStep default + per-HPA override (§7.5) | T05, T06 |
| 12 stage profiles | D9 | 📐 | — | H | 08 | `DemandProfile` per stage (§8.2) | unit tests |
| 13 logical vs physical | E12 | 🔬 | E12 | M | — | report only; `Schedulable` is never claimed | T23 |

### C. Reservation and concurrency

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 14 concurrent approvals | D2 | ⚠️ | F-03 | C | 16 | ledger compare-and-swap (L1) | T07, T25 |
| 15 durable reservation | D3 | 📐 | — | C | 14 | ledger + RR mirror | T09 |
| 16 atomic approval | D2 | ⚠️ | F-03 | C | — | 200 only after CAS | T25 |
| 17 stale approvals | R1 | 📐 | — | H | 15 | re-check per gate call; Approved→Queued | T08 |
| 18 ownership | §6 | ❌ | — | H | 15 | ownerRef + finalizer | T10, T12 |
| 19 restart recovery | §6 | 📐 | — | H | 15 | stateless reconcile from ledger | T09 |
| 20 expiry / abandoned | approvalTTL | 📐 (partial) | — | H | 18 | §8.3 | T10 |
| 21 idempotency | §6 | 📐 | — | H | 26 | deterministic RR name from template hash | duplicate-webhook test |
| 22 conflicts and races | — | ❌ | — | H | 14 | CAS retry; `RetryOnConflict` for status | T25 |
| 23 unrelated consumers | §6 "Honesty" | ⚠️ | no enforcement | C | 15 | detection now; R-b after spike S2 | T15 |
| 24 queue fairness | §6 strict FIFO | 📐 | head-of-line blocking | M | 14 | FIFO with aging + a "fits-now" skip limited to N passes | T07b |

### D. Flagger and GitOps integration

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 25 gate before consumption | D1, E4 | 🔬 | E4 ✅; E7, E8d bypasses | C | — | keep; close bypasses (35) | T01, T04 |
| 26 bind approval to spec | D8, F-04/05 | ⚠️ | CRD defects | C | 08 | `candidate.templateHash` + immutable spec | T13 |
| 27 commit during Blue/Green | R5, E7 | 🔬 | E7 | H | 26 | template watch; abort policy (decision 3) | T13 |
| 28 stale approval reuse | D8 | 📐 | — | H | 26 | hash check on every gate call | T13 |
| 29 ownership conflicts | — | ❌ | §3.2 | M | — | ownership matrix (docs) | review |
| 30 no reconciler fights | principle | 📐 | — | H | — | write no non-owned fields | e2e check of managedFields |
| 31 failed promotion detection | E10 | 🔬 | E10 | H | — | Canary `Failed` + primary updated/ready mismatch | T11 |
| 32 rollback capacity (Flagger) | F-12 | ❌ | — | H | 07 | experiment S3 | T14 |
| 33 GitOps consistency | — | 📐 | — | M | 30 | levers are hooks only; recovery via Git | T14 |

### E. Admission and enforcement

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 34 webhook needed? | — | decision | §7.1 | M | — | no pod webhook; VAP guardrails | review |
| 35 bypass paths | E7, E8d | 🔬 | E7, E8d | H | 26 | VAP for `replicas`; template watch; audit for unmanaged | T13, T18 |
| 36 direct deploy / manual scale | — | ❌ | — | M | 35 | detection + audit reporting | T18 |
| 37 HPA protected while candidates restricted | — | 📐 | — | H | 11, 23 | `H` + production-first yield | T05, T24 |
| 38 fail-open/closed per mode | R4, F-16 | ⚠️ | E11 | H | — | §7.4 table | T19, T21 |
| 39 never block recovery | F-10, F-11 | ❌ | verified code | C | 38 | break-glass + bounded hold + override | T24 |
| 40 exclusions, overrides, authz | — | ❌ | — | M | 39 | policy binding label; RR override restricted by VAP | review + test |
| 41 PriorityClass / scoped quotas | D4, F-13 | 📐 | F-13 | L | — | document; keep scoped quotas `Unsupported` | doc |

### G. Reliability and security

| CAP | Existing ID | Status | Evidence | Pri | Depends on | Recommended solution | Acceptance |
|---|---|---|---|---|---|---|---|
| 42 restart | §6 | 📐 | — | H | 15 | = CAP-19 | T09 |
| 43 HA / leader | D2 | ⚠️ | F-03 | H | 14 | 2 replicas, PDB, ledger CAS | T25 |
| 44 API server unavailable | — | ❌ | — | M | — | gate answers 503 (Flagger holds); no decisions without live reads | fault test |
| 45 webhook timeouts | — | ❌ | Flagger timeout 10 s | L | — | decision budget < 5 s, else 503 | latency metric |
| 46 retry / backoff | — | ❌ | — | M | — | controller-runtime rate limiter; capped requeue | unit |
| 47 orphan cleanup | — | ❌ | — | M | 18 | ledger GC | T10 |
| 48 upgrade compatibility | — | ❌ | — | M | 49 | rolling upgrade with ledger compatibility | Helm upgrade test |
| 49 CRD versioning | — | ❌ | v1alpha1 only | M | — | breaking changes only in v1alpha1; v1beta1 with conversion later | — |
| 50 security / RBAC | §8 | 📐 | role.yaml scaffold | H | — | least privilege; RBAC for R-b needs approval | RBAC audit |

### H. Observability

Planned (§13); not started. Medium priority overall; the decision metrics are High because the Release Guard can't be operated without them.

---

## 11. Proposed CRD and controller changes (v1alpha1, unreleased, so breaking changes are acceptable)

### CapacityPolicy

- `mode`: `audit | releaseGuard` (rename `enforce`), with `namespaceGuard` reserved and rejected until implemented.
- Namespace binding by label `capacityops.io/policy: <name>` (replaces the selector overlap problem, F-14). Keep `namespaceSelector` only for audit-wide reporting, or drop it.
- `resources`: add `ephemeralStorage`.
- `hpaHeadroom.mode`: `None | NextScaleStep (default) | Percent | Replicas | MaxReplicas`, plus a per-HPA annotation override.
- `candidateGrowth`: `Initial | Headroom (default) | MaxReplicas`.
- `promotion`: `{ reserve: true, confirmPromotion: false, holdTimeout: 10m }`.
- `reservation.mode`: `Logical (default) | QuotaBacked (experimental, after S2)`.
- Timeouts: `approvalTTL`, `queueTimeout`, `deployingStallAfter`.
- `status.ledger` (L1), `status.conditions`, `matchedNamespaces`.

### ReleaseRequest

- **Whole spec immutable** except `cancel` and `override` (CEL `self == oldSelf` on the remaining fields) (F-04).
- `spec.revision` becomes optional (a human label). New `status.candidate: {templateHash, podDemand{requests,limits}, initialReplicas}` computed by CapacityOps (F-05). Drop "identifies revision" from `flagger.checksum`.
- `status.stages[]: {name, demand, reserved, consumed}` replaces `green` and `estimatedSurge` (F-07).
- `status.reservation: {ledgerSequence, resources, stage, holds}`.
- Conditions:
  - existing: `CapacityAvailable`, `Approved`, `Reserved`, `CapacityConflict`;
  - new: `Stalled`, `Bypassed` (release pods seen without approval), `FailedPromotion`, `ReservationReleased`.
- New phase `Promoting`; fix the `IsTerminal` comment (F-06).
- ownerReference to the Canary or target; finalizer `capacityops.io/reservation`.
- `spec.override: {reason}`. Who may set it is restricted by a VAP (an admission check on the user's group); it is honoured only in policies that allow it.

### Controllers and services

`AdmissionService` (ledger CAS) is shared by:

- `PolicyController` (binding, ledger garbage collection);
- `ReleaseController` (lifecycle, re-check, stall);
- `FlaggerGate` (a plain HTTP gate on its own port, ClusterIP plus NetworkPolicy; TLS optional);
- `CanaryObserver` (dynamic informer, only if the CRD exists);
- `QuotaObserver` (conflict detection, production-first yield).

---

## 12. Regression test matrix

Shared baseline:

- **Runners:** "envtest" = host processes, no Docker. "Kind" = one node, lab kubeconfig, guarded (fix F-02 first). "CI-Kind" = GitHub-hosted runner, recommended for anything Kind-based while local memory is short.
- **Evidence for every test:** the `lab/kind` timeline (quota, pods, Deployments, Canary, hooks), RR status and events, operator metrics, and `verify.py`-style machine assertions. Pass/fail is asserted on *Kubernetes state* (pod counts, `FailedCreate` events, quota series), not on the operator's answer.
- **Cleanup for every test:** delete namespace `lab`, then reset `hookrec`. Cluster-level cleanup: `kind delete cluster --name capacityops` only.

Prior evidence refers to Phase 1 experiments and to the original brief's 21 acceptance tests (#n).

| ID | Initial conditions | Procedure | Without CapacityOps | With CapacityOps (expected) | Acceptance criteria | Metrics and evidence | Runner | Prior evidence |
|---|---|---|---|---|---|---|---|---|
| T01 | quota fits G+S+H | release rev-b | succeeds (E1) | approved first call; Completed; ledger empty afterwards | 0 `FailedCreate`; RR Completed; reservation released after the last pod is gone | decisions_total{Fits}, reserved gauge back to 0 | Kind | E1, #1, #12 |
| T02 | `requests.cpu` short by 1 pod | release | partial Green (E2) | Queued, reason names `requests.cpu` and the quota | Green `spec.replicas` stays 0; 0 Green pods | rejections{reason=Insufficient} | Kind | E2, #2 |
| T03 | `requests.memory` short | release | partial Green | Queued (memory) | as T02 | as T02 | Kind | #3 |
| T04 | quota fits ⅔ of Green | release | 2 of 3 Green, Failed (E2) | Queued; no Green pods | 0 Green pods; quota unchanged | quota series | Kind | E2 |
| T05 | HPA (min 2, max 4), load, quota fits Green+H | release, load during analysis | n/a | approved; HPA reaches its target during the release | production ready = desired within 30 s of rescale | HPA series | Kind + Metrics Server | E3a |
| T06 | as E3b (Green would leave 1 free) | release + load | **deadlock** (E3b) | Queued because `H` doesn't fit; HPA scales freely | production 4/4; no `FailedCreate` on the primary RS | headroom gauge | Kind + Metrics Server | E3b, #7 |
| T07 | two Canaries, capacity for one | trigger both within 1 s | both partial | exactly one approved, one Queued; the second approved after the first completes | never two reservations over capacity (assert on ledger history) | ledger sequence, decision latency | Kind (+ envtest race variant) | #9 |
| T07b | big release queued, small ones arrive | fairness | n/a | aging prevents starvation; bounded skip | big release approved within its aging bound | queue wait histogram | envtest | — |
| T08 | approved, then an unmanaged pod eats capacity before Green | create a pod after approval, before the next gate call | partial Green | re-check → Queued; no 200 | 0 Green pods; RR Approved→Queued | stale_approvals_total | Kind | R1 |
| T09 | Approved and Deploying RRs | kill the operator pod mid-release | n/a | after restart: same ledger; no duplicate reservation; release completes | ledger before = after; Completed | restart count, reconcile errors | Kind | #14 |
| T10 | Approved, Canary never progresses | wait for `approvalTTL`; delete the Canary in a variant | n/a | Expired; ledger entry removed; finalizer cleans up | no orphan ledger entries after GC | expirations_total | envtest + Kind | #15 |
| T11 | Green fits, promotion doesn't (E10c) | release | promotion fails, Green stays (E10) | Queued at the start (`G+S`), or held at confirm-promotion then aborted after holdTimeout | no `FailedCreate` on the primary; primary never mixed | promotion_holds_total | Kind | E10, #8 |
| T12 | force a failed promotion (quota cut during `Promoting`) | release | Green keeps running | `FailedPromotion` condition; reservation held while Green pods exist | reservation released only after 0 Green pods | conflict gauge | Kind | E10, #13 |
| T13 | release `Progressing`; a larger revision is committed | patch the target template | gate not re-called (E7) | Superseded + re-evaluation; abort via `rollback` if it doesn't fit (decision 3) | no unapproved pods of a non-fitting revision survive > 2 intervals | bypass_detected_total | Kind | E7, #16 |
| T13b | as T13 but during `Promoting` | patch during promotion | [UNVERIFIED] | documented behaviour; no double-booking | measured peak ≤ reserved | quota series | Kind | — |
| T14 | failed promotion, then Git revert to the last promoted revision | revert | [UNVERIFIED, F-12] | recovery release admitted (recovery policy) | primary restored to the last good hash | — | Kind | F-12 |
| T15 | approved (logical), unmanaged pod consumes the reserved amount | create pod | n/a | `CapacityConflict=True` + Warning; R-b variant: unmanaged pod **rejected by quota** | R-a: condition within 30 s; R-b: unmanaged pod `FailedCreate` | conflicts_total | Kind | #20 |
| T16 | two quotas (cpu-only, memory+pods) | release that fits one, not the other | partial | Queued, reason names the binding quota | correct quota named | — | envtest + Kind | #6 |
| T17 | app with 30 s graceful shutdown | release with promotion | peak = 2×N_p | `S` reserved; no promotion refusal | quota peak ≤ baseline + G + S | peak gauge | Kind | E1 |
| T18 | plain Deployment update (no Canary) in a governed namespace | `kubectl set image` | normal rollout | audit report only; never blocked | no interference; `Bypassed`/audit event | audit_events_total | Kind | #19 |
| T19 | operator scaled to 0; production HPA under load | load | n/a | production scales normally (no dependency) | HPA reaches desired | — | Kind | — |
| T20 | audit mode, insufficient quota | release | partial Green | **no gate configured**; risk reported; no blocking | rollout identical to "without"; RR records Insufficient | audit decisions | Kind | #17 |
| T21 | gate endpoint unavailable | release | held in Waiting (E11) | release guard: held, documented; break-glass procedure works | break-glass releases within 1 interval of the Git change | gate_errors | Kind | E11 |
| T22 | LimitRange defaults, containers without requests | release | — | demand equals the admission-charged amount | engine prediction = envtest admission result (exact quantity) | — | **envtest** | — |
| T23 | quota fits; no node fits (64-CPU pod) | release | Pending pods (E12) | approved; RR notes "physical capacity not evaluated"; stall detection | `Stalled` condition within `deployingStallAfter` | stall gauge | Kind | E12 |
| T24 | active reservation; production restart or manual scale-up | `rollout restart` of the primary | — | production proceeds (logical); R-b: placeholders yield | production ready; yield ≤ 15 s (R-b) | yield_total | Kind | — |
| T25 | two operator replicas, forced split-brain (both deciding) | run two managers without leader election against one API (envtest) and race 100 decisions | n/a | ledger CAS: zero over-commit | Σ approved ≤ capacity in every ledger version | CAS conflicts_total | **envtest** | #9 |

Brief tests not in T-list: #5 (no ResourceQuota → T01 variant), #10 (duplicate webhooks → T07 variant), #11 (quota increase → T02 variant), #18 (enforce → covered by T02/T04), #21 (Helm install/upgrade → Phase E).

**Failure-injection recovery plan:** applies to T09, T19, T21 and T24, all inside the `capacityops` cluster only.

- Before each: check local memory headroom; abort if it is insufficient.
- On any sign of degradation of other local workloads (container restarts, OOM): `kind delete cluster --name capacityops` immediately.
- Never pause or stop other containers, or change container-runtime settings.

---

## 13. Observability plan

**Metrics (Prometheus format; no Prometheus or Grafana installed by CapacityOps).** Labels are limited to `namespace`, `policy`, `mode`, `decision`, `reason` (enum), `stage`, `resource`. **Never** release names, revisions, hashes or pod names.

| Kind | Metrics |
|---|---|
| Counters | `capacityops_decisions_total{decision,reason}`, `_stale_approvals_total`, `_expirations_total`, `_conflicts_total`, `_bypass_detected_total`, `_promotion_holds_total`, `_yields_total`, `_ledger_cas_conflicts_total` |
| Gauges | `capacityops_releases{phase}`, `_queue_depth`, `_reserved{resource}`, `_protected_headroom{resource}`, `_available{resource}` (min across quotas) |
| Histograms | `capacityops_decision_duration_seconds`, `_gate_request_duration_seconds`, `_queue_wait_seconds` |
| Reconcile health | controller-runtime defaults (reconcile errors, workqueue) |

**Other signals**

- Kubernetes Events on RR, Canary and policy objects.
- Structured logs with `release`, `revision` and `hash` as *log fields* (not metric labels).
- Printer columns.

**Alerts:** example PromQL in the docs only: conflict > 0, queue wait > `queueTimeout`/2, gate error rate, stalled releases.

**Dashboards:** **out of scope** per the original brief ("Do not build a dedicated dashboard", "Grafana dashboards" excluded). An integration lab may build one from these metrics. This is flagged as a scope conflict with the new brief, which asks only to *evaluate* dashboards.

---

## 14. Dependency map

```mermaid
flowchart TD
  F01[F-01/F-02 safety fixes] --> B
  CRD[CRD contract fixes F-04..F-09, F-14] --> B
  subgraph B[Phase B engine]
    C08[CAP-08 pod demand] --> C09[CAP-09 multi-quota]
    C08 --> C10[CAP-10 dimensions]
    C08 --> C12[CAP-12 stages]
    C11[CAP-11 headroom] --> C02[CAP-02]
    C12 --> C04[CAP-04]
  end
  B --> C
  subgraph C[Phase C ledger and reservations]
    C16[CAP-16 CAS ledger] --> C14[CAP-14] --> C15[CAP-15]
    C15 --> C17[CAP-17] & C18[CAP-18] & C19[CAP-19]
    C18 --> C20[CAP-20] --> C47[CAP-47]
  end
  C --> D
  subgraph D[Phase D Flagger lifecycle]
    C26[CAP-26 binding] --> C27[CAP-27] & C28[CAP-28]
    S1[Spike S1 Flagger unknowns] --> C31[CAP-31] & C07[CAP-07/32]
    S2[Spike S2 quota-backed holds] --> C23[CAP-23 enforce]
  end
  D --> E[Phase E guardrails, HA, Helm]
  E --> F[Phase F observability + T01-T25]
  F --> G[Phase G integration lab / GKE]
```

---

## 15. Implementation phases

These are evaluated against the proposed A–G sequence, with changes. Original-brief phase numbers are in parentheses.

| Phase | Scope | Entry criteria | Exit criteria (all mandatory) | Regression tests | Rollback | Complexity | Infra |
|---|---|---|---|---|---|---|---|
| **A** Review (this) + hygiene | this review; F-01 (remove or guard scaffold e2e), F-02 (lab guard checks the node name), F-17 (record decisions), docs corrections | user approval | review accepted; decisions recorded; safety fixes merged; CI green | existing envtest + lint | `git revert` | S | none |
| **B** Engine (2) | CRD contract fixes; `internal/capacity` (CAP-08..13, stage profiles, headroom modes); envtest admission parity | A done; decisions on headroom default and D9 `N_g` | ≥ 90% coverage of `internal/capacity`; T22 and T16 (envtest) pass; parity holds for every case in the table; no cluster used | unit + envtest | revert; CRDs unreleased | M | host only, ~0.5 GiB for envtest [estimate] |
| **C** Ledger and reservations (2–3) | L1 ledger, AdmissionService, ReleaseController for **manual** RRs, queue with aging, TTL, finalizers, restart recovery | B | T25 (zero over-commit over 100 races), T07/T10/T09 envtest variants, idempotency tests | B suite + new | revert; ledger is status (rebuildable) | L | host only |
| **D** Flagger lifecycle (3) | gate HTTP, template-hash identity, Canary observer, confirm-promotion (opt-in, bounded), rollback-hook policies, failed-promotion handling; **spikes S1** (F-11, F-12, T13b) and **S2** (quota-backed holds) **before** finalising D's design | C; Kind capacity available (CI-Kind or freed memory) | T01–T08, T11–T15, T17, T20, T21, T23 pass in Kind; S1 and S2 written up | all prior + Kind suite | revert; lab cluster deleted | L | Kind ~1.2–1.6 GiB [estimate; measure first] → **CI-Kind recommended** |
| **E** Guardrails and reliability (4–5) | VAP guardrails, break-glass + override, HA (2 replicas, PDB), RBAC review, Helm chart (install/upgrade/uninstall), image CI with scanning | D | T09, T19, T21, T24, T25 (Kind), Helm #21; RBAC has no write on workloads; Namespace Guard decision recorded | all prior | `helm rollback`; revert | M | Kind / CI-Kind |
| **F** Observability + full regression (6) | metrics (§13), events, docs; automate T01–T25 in CI-Kind; Experiments B/C | E | the whole matrix green twice on fresh clusters; measured before/after published | full matrix | revert | M | CI-Kind |
| **G** Integration lab and GKE (7–8) | install into a shared integration cluster; GKE Terraform (approval and cost first) | F; capacity agreed with the integration lab owner; user approval for GKE | matrix subset green in the integration lab; GKE run + destroy | subset | uninstall chart; `terraform destroy` | M | shared integration cluster; GKE (paid) |

**Changes vs the proposed A–G sequence**

1. Safety hygiene is folded into A.
2. CRD contract fixes move to the **start of B** (the engine consumes them).
3. The Flagger-behaviour spikes are explicit entry tasks of D, because the reservation design depends on them.
4. Helm moves into E (the original brief had it in Phase 5).
5. Kind-based suites run in **GitHub Actions** while local memory is short. GitHub documents public-repo `ubuntu-latest` runners as 4 vCPU / 16 GB [UNVERIFIED here].

**Gate rule:** a phase is incomplete if any critical acceptance criterion fails.

---

## 16. Risk assessment

| Priority | Risks |
|---|---|
| **Critical** | Concurrency without fencing (F-03 → CAP-14/16/25); approval not bound to spec (F-04/F-05 → CAP-26); unenforced reservations misrepresented as protection (CAP-23); recovery blocked during outage (F-10 → CAP-39) |
| **High** | Defaults block all releases (F-08); confirm-promotion outage hold (F-11); failed-promotion recovery unknown (F-12); bypasses E7/E8d (CAP-35); e2e can hit the wrong cluster (F-01); no local Kind capacity (F-19); stale approvals (R1); premature release (R2) |
| **Medium** | Policy overlap (F-14); ephemeral storage and LimitRange rejections (F-09); accounting race R3; queue fairness; version skew (F-20); lab guard (F-02); gate transport undefined (F-15); public Git history (F-17) |
| **Low** | PriorityClass misconception (F-13); scaffold leftovers (F-22); doc mismatch on rollback hooks (F-21); lab drift (F-18) |

---

## 17. Local infrastructure requirements

The development machine (16 GB RAM) shares its container runtime with other projects' local clusters. At review time there was not enough free memory for a CapacityOps Kind lab (F-19). Measurements are kept private.

**Per-phase needs**

| Phase | Needs |
|---|---|
| A, B, C | no Docker; envtest runs etcd and kube-apiserver as host processes (estimate < 0.6 GiB) |
| D–F | a CapacityOps Kind lab estimated at 1.2–1.6 GiB (never measured; measure on the first CI run) |

**Rules before any future cluster start**

- Check local memory headroom first (at least 2 GiB free in the container runtime).
- Never start more than one CapacityOps cluster.
- Never stop or alter other projects' clusters or container-runtime settings.

If these are not met, **use CI-Kind** or schedule a window.

---

## 18. Rollback and recovery per phase

| Phase | Recovery |
|---|---|
| A–C | code only, `git revert`; envtest leaves nothing behind |
| D–F | everything lives in namespace `lab` of cluster `capacityops`; recovery = `kind delete cluster --name capacityops`; CI runners are disposable |
| E (Helm) | `helm rollback`; CRDs are not deleted on uninstall (to be documented); VAPs are removed with the chart (`failurePolicy` chosen per rule) |
| G | uninstall the chart from the integration cluster (CapacityOps never writes other projects' objects); GKE: `terraform destroy` + verification of zero billable resources |

---

## 19. Future enhancements (evaluate only)

| Enhancement | Class | Notes |
|---|---|---|
| Physical node capacity (allocatable minus requests) | **estimated** | a point-in-time snapshot; scheduler semantics are not replicated |
| Cluster Autoscaler max capacity, node-pool limits | **future-provisioning dependent** | capacity that *may* appear; never treat as guaranteed |
| Affinity, taints, topology spread, zones | estimated | needs scheduler simulation; high complexity |
| PV scheduling constraints | estimated | zone-bound volumes |
| Pod IP availability | estimated | CNI-specific (out of scope in the original brief) |
| AWS/GCP quotas | future-provisioning dependent | out of scope in the original brief |
| Cost estimation | estimated | outside the core promise |
| Historical prediction | estimated | needs metrics; excluded by "no utilisation for quota" |

**Guaranteed** capacity, in CapacityOps terms, exists only where `ResourceQuota` enforces it (quota-backed holds). Everything else is reported with its class.

---

## 20. Unverified items and how to settle them

| # | Claim | Settle by |
|---|---|---|
| U1 | Pods with `schedulingGates` are charged by ResourceQuota and never scheduled | spike S2 (Kind) |
| U2 | Cluster Autoscaler ignores gated pods | GKE phase |
| U3 | A Git revert after a failed promotion does not restore the primary (F-12) | spike S1, T14 |
| U4 | An outage during `WaitingPromotion` holds Green indefinitely (F-11) | spike S1 |
| U5 | A template change during `Promoting` rolls Green and adds demand | T13b |
| U6 | The apex Service selects only the primary in kubernetes-provider Blue/Green | S1 (inspect Services) |
| U7 | envtest's ResourceQuota/LimitRanger admission gives exact admission parity | Phase B entry (plugins are enabled per controller-runtime config [verified-code]) |
| U8 | HPA default scale-up behaviour (100% or 4 pods per 15 s) | Kubernetes docs check + T05 |
| U9 | The Kubebuilder webhook server starts without handlers or certificates | Phase D, run the manager |
| U10 | GitHub runner size for public repos | first CI-Kind run |
| U12 | Flux prune does not touch CapacityOps-created pods | S2 in an integration cluster or with Flux in the lab |
| U13 | Lab memory footprint | first CI-Kind run (record `kubectl top`/cgroup stats) |

---

## 21. Decisions needed from the user

1. Approve this review and the revised sequence (§15).
2. HPA headroom default `NextScaleStep`, plus Green reserved at its initial size with headroom (revising D9's `N_g`; D9's `S` is kept).
3. Audit mode without a gate webhook (open since Phase 1).
4. Abort non-fitting mid-rollout revisions through the `rollback` hook (open since Phase 1).
5. Whether to run spike S2 (quota-backed holds), knowing that adopting it later requires pod create/delete RBAC in governed namespaces.
6. Kind testing in GitHub Actions instead of locally while local capacity is constrained.
7. Keeping exactly two CRDs (ledger in `CapacityPolicy.status`), or allowing per-namespace Leases (L2).
8. Environment-specific notes in public Git history: rewrite or leave (F-17).
9. Scope: Namespace Guard as redefined (no pod webhook), dashboards out of scope, Argo Rollouts interface-only.
