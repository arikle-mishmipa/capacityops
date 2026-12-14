# Phase E: admission guardrails, gate security, break-glass, HA and packaging

Date: 2026-12-13. Branch: `feature/phase-e`. This document is the Phase E design record: what each guardrail guarantees, how it fails, how to operate it, and the evidence for it. Test results are in §11 and in [PROJECT_STATUS.md](../PROJECT_STATUS.md). Architecture decisions D37–D43 and risks R31–R38 are recorded in [architecture §9 and §10](architecture.md).

**Scope.** CapacityOps protects releases inside its supported model: Deployments released by Flagger (Blue/Green, `provider: kubernetes`) or by direct ReleaseRequests, in namespaces selected by a CapacityPolicy. It does not protect arbitrary workloads, pods created outside that model, or StatefulSets.

## 1. Five things that are easy to confuse

| Layer | What it is | Guarantee | Where it runs |
|---|---|---|---|
| **Static admission validation** | CEL rules on one object at a time (`ValidatingAdmissionPolicy`) | an object that breaks the rule is refused by the API server, whether or not CapacityOps runs | kube-apiserver |
| **Revision locking** | a static rule whose parameter is the ledger: while a Deployment has an open ledger entry its pod template cannot change | a reserved release keeps the revision that was approved; holds while CapacityOps is down | kube-apiserver (reads `CapacityPolicy.status` through the policy's parameter informer) |
| **Logical reservation** | a ledger entry written with compare-and-swap (§6 of the architecture) | managed releases are never approved against the same capacity | CapacityOps |
| **Dynamic capacity validation** | the engine's fit test against live quota, LimitRanges, HPAs and the ledger | an answer for one snapshot; re-checked at each gate call and reconcile | CapacityOps |
| **Actual quota enforcement** | Kubernetes `ResourceQuota` admission | the only layer that stops a pod from consuming quota; it knows nothing about reservations | kube-apiserver |

A reservation holds no Kubernetes quota. Admission validation does not make it hold any: it only stops the reserved workload from changing under the reservation. An unmanaged pod can still consume quota a managed release has reserved (R17, CAP-23); the release then queues or fails at quota admission, and CapacityOps reports `CapacityConflict`.

## 2. Admission architecture (D37)

**Evaluated first: `ValidatingAdmissionPolicy`** (GA in Kubernetes 1.30). Its guarantees are sufficient for every Phase E requirement, so no admission webhook was added.

| Requirement | VAP? | How |
|---|---|---|
| refuse a template change while a release is reserved | yes | `paramKind: CapacityPolicy`, `paramRef.selector: {}`; CEL reads `params.status.reservations` (measured in envtest: denial 2.6 ms after the ledger write, no retry) |
| confirm the lock is in force before approving | yes | the same policy refuses a dry-run probe with a fixed message (§3) |
| protect ledger and approval status | yes | `request.userInfo.username` must be the operator's ServiceAccount |
| authorize break-glass | yes | `authorizer` check on a virtual resource (§6) |
| require the gate on enforced Canaries | yes | `namespaceObject` labels evaluated against each policy's selector |
| refuse a pod that would eat reserved capacity | **no** | needs quota usage and arithmetic over the ledger at pod admission: a webhook on the pod path. Not built (D41): its failure mode would sit in production recovery's path |

**Limits of CEL policies** (each is reflected in a fail-closed rule or a documented risk):
- **No transactions.** Two admission requests are evaluated independently; two concurrent template updates can both pass before the lock exists. The gate closes this: it re-reads the target after confirming the lock and answers 200 only if the live revision is the approved one (E09). The two decisions are not atomic; the re-read makes the outcome safe.
- **Parameters come from an informer in each API server.** A new ledger entry becomes visible to the policy after a short delay, independently in every API server (R31). The confirmation probe (§3) proves visibility only on the API server that answered it.
- **No arithmetic over live usage.** CEL cannot read `ResourceQuota.status.used` or list pods.
- **Missing parameters.** `parameterNotFoundAction: Allow`: with no CapacityPolicy there is nothing to lock. A policy with no status has no entries, so nothing is locked; the gate then refuses to approve because the probe is not refused (§3).
- **Absent fields are errors in CEL.** `request.subResource` and `request.dryRun` are absent when empty or false; every optional field is guarded with `has()`. With `failurePolicy: Fail` an unguarded field would deny every matching request (a real defect found by envtest during Phase E).
- **Cost.** Each lock check is one `exists` over at most 256 ledger entries per policy, well inside the per-expression cost budget.

**Policies shipped in the chart** (each can be switched off in `values.yaml`):

| Policy | Matches | Refuses | Never evaluated |
|---|---|---|---|
| `revision-lock` | Deployment CREATE, UPDATE (template changed), DELETE; operator dry-run probes | a change to a Deployment that is the target of a `Reserved` or `Active` entry in any ledger, unless an Active break-glass grant covers it | scale subresource, `spec.replicas`-only updates, status, metadata-only updates, `kube-system`, `kube-public`, `kube-node-lease` (configurable), pods, ReplicaSets, HPAs |
| `status-integrity` | `capacitypolicies/status`, `releaserequests/status` UPDATE; ReleaseRequest CREATE with `spec.source: Flagger` | any writer but the operator ServiceAccount | direct ReleaseRequests (`source: Direct`), spec edits |
| `breakglass` | CapacityPolicy CREATE, UPDATE | an added or changed grant whose `requestedBy` is not the caller, or whose caller may not `create` `breakglasses` in the grant's namespace | removing a grant |
| `require-gate` | Flagger Canary CREATE, UPDATE | a Canary in a namespace selected by an **enforce-mode** policy that does not call the CapacityOps gate at both `confirm-rollout` and `confirm-promotion`, unless an Active break-glass grant covers it | audit namespaces, unselected namespaces, Canary status |

**Fail-open and fail-closed, by operation.**

| Operation | CapacityOps down | Policy cannot be evaluated (`failurePolicy: Fail`) | Chart uninstalled |
|---|---|---|---|
| New managed release (template change of an unlocked target) | admitted; Flagger's gate call fails, so the rollout waits (**closed**) | not matched (template changes of unlocked targets are allowed by the rule itself only after evaluation: **closed**, the change is refused) | admitted; no gate, no lock (**open**, nothing left behind) |
| Template change of a locked target | refused (**closed**) | refused (**closed**) | admitted |
| Production scaling (HPA, `kubectl scale`, scale subresource) | admitted | **never matched**: admitted | admitted |
| Production recovery (pod replacement, primary rollback, node drain) | admitted: pods, ReplicaSets and the primary are not guarded | admitted (not matched) | admitted |
| Break-glass grant | admitted if authorized; honoured by the lock at once; status written when CapacityOps returns | refused (**closed**: a grant needs a successful authorization check) | n/a |
| Audit-mode namespaces | nothing is locked (audit writes no ledger entries) | nothing matched except Deployment changes, which are allowed (no entries) | n/a |

"Cannot be evaluated" means a CEL runtime error or the API server's parameter informer not being synced. Matching is narrowed by `matchConditions` first, so scaling and status writes never reach evaluation and cannot fail closed.

## 3. Revision lock (D37) and its state machine

The lock is the ledger: an entry in state `Reserved` or `Active` locks its target Deployment's pod template (and its deletion). `Releasing` and removed entries do not lock. Break-glass grants unlock one namespace or one workload.

```mermaid
stateDiagram-v2
    [*] --> Unlocked
    Unlocked --> Pending: ledger CAS writes a Reserved entry (approval)
    Pending --> Confirmed: dry-run probe refused with "capacityops-lock-confirmed"
    Pending --> Unlocked: probe never refused (20 tries) -> gate answers 503, entry expires unclaimed
    Confirmed --> Answered200: re-read target == approved revision
    Confirmed --> Superseded: re-read target != approved revision -> 409, request superseded
    Answered200 --> Active: Green pods attributed (rollout started)
    Active --> Releasing: Canary Succeeded / Failed, request cancelled or superseded
    Releasing --> Unlocked: ReleaseSafe (Green gone or promoted), entry removed
    Confirmed --> Covered: Active break-glass grant
    Active --> Covered: Active break-glass grant
    Covered --> Active: grant removed, Expired or Invalid
    Superseded --> Unlocked: entry released
```

**Before the approval is usable.** The gate answers `confirm-rollout` with 200 in enforce mode only after:
1. the ledger entry exists (CAS write);
2. a dry-run create of a ReleaseRequest annotated `capacityops.io/lock-probe: <target>` is refused by the `revision-lock` policy with the message `capacityops-lock-confirmed`, which proves that this API server's policy sees the entry; and
3. the target is re-read and its revision equals the approved identity.

Otherwise it answers 503 ("held") or 409 (changed), and Flagger retries on its next interval. Flagger creates Green pods only after a 200, so no Green pod of an unapproved revision can start through Flagger (E01 race, Kind).

**What the lock binds.** The ledger entry carries the target's namespace and name, the request UID, the release identity (a hash of the canonical pod template and the capacity-relevant Deployment fields) and the policy UID. The lock refuses any template change, deletion or re-creation of that target while the entry is open, so the approved identity cannot drift. A stale approval cannot authorize anything: authorization is `reservation.Authorize` against the ledger and the live revision, never request status (D12).

**What it does not block.** Flagger's own operations on the target are scale-only (`spec.replicas`), which are not evaluated; promotion copies the template into the primary, which is never locked; Flagger's rollback scales the target to zero. Production scaling and recovery touch the primary, pods and HPAs only.

**Bypass routes, and what closes each.**

| Route | Closed by |
|---|---|
| direct `kubectl` update, `set env`, `rollout restart`, `apply`, `replace` | `revision-lock` (E07) |
| FluxCD or any GitOps controller applying a new revision | `revision-lock`; Flux retries until the release ends, then applies (E02, E03) |
| pod-template label or annotation change | `revision-lock` compares the whole template (E08) |
| Deployment metadata labels or annotations (do not start pods) | not guarded by design; cannot change the revision |
| delete and re-create the target | `revision-lock` covers DELETE and CREATE |
| concurrent writers racing the approval | gate re-read after confirmation (E09, E01 race) |
| forging request or ledger status | `status-integrity`, RBAC (E16, C25) |
| a manufactured Flagger-sourced ReleaseRequest | `status-integrity`; the gate also refuses names it did not create (D29) |
| removing the gate hooks from the Canary | `require-gate` (E16) |
| a forged gate call | caller verification and NetworkPolicy (§5) |
| relabelling the namespace out of the policy | not prevented; needs namespace update rights (cluster administration). Existing locks stay, because the lock reads every ledger regardless of selectors |
| a Deployment with no Canary and no request in an enforced namespace | **not closed**: such a workload is unmanaged (R17). Direct ReleaseRequests are advisory |

## 4. Audit mode lifecycle (D38)

Audit requests never write ledger entries, so nothing is locked and nothing is reserved. Phase D left a Flagger audit request `Approved` forever. Phase E records the real outcome:
- `Approved` → `Deploying` when the Canary starts analysing after the request was created (or, for direct requests, when the rollout starts);
- `Deploying` → `Completed` (`CanarySucceeded`) or `Failed` (`CanaryFailed`) from a terminal Canary phase newer than the request (D31's rule); direct requests complete when the rollout finishes;
- a request whose revision was replaced mid-rollout ends `Superseded`.

The status is derived from live Canary and Deployment state on every reconcile, so a restart resumes where it stopped (E21).

## 5. Gate security (D39)

Flagger 1.45.0 webhooks carry only a URL, a timeout and metadata: no headers, no client certificates, no tokens. Application-level authentication of the caller therefore has to come from the network and live cluster state.

1. **NetworkPolicy** (chart, on by default): ingress to the gate port only from pods matching the Flagger selector in the Flagger namespace. Health probes come from the kubelet on the node. Enforcement depends on the CNI; the Kind tests prove it with traffic for kindnet (E15), not with the manifest.
2. **Caller verification** (on by default): for every call, the gate reads pods (uncached) and requires that the connection's source IP belongs to a Running, non-terminating, non-hostNetwork pod in the Flagger namespace that matches the selector and runs as the Flagger ServiceAccount. Otherwise 403, before the payload is read. This is as strong as the CNI's protection against IP spoofing; it is not cryptographic authentication.
3. **Answers come from live state, not from the payload.** The payload only names a canary. The revision is the live target template; approval is the ledger; a replayed or stale payload can only make CapacityOps evaluate the current state (E16). One exception was found on Kind and fixed: a replayed `confirm-rollout` for the revision Flagger had just promoted used to open a new attempt, with a reservation and a lock, for a rollout that would never start. Flagger calls `confirm-rollout` only for a target that differs from its last applied spec, so when the live revision's request is the latest promotion and `status.lastAppliedSpec` equals `status.lastPromotedSpec`, the gate now answers 409 and creates nothing. A rollback to that revision after a failed later revision still gets a new attempt (envtest E16; Kind E16.3/E16.4). The `rollback` hook answers 200 only for a definite enforce-mode refusal of the running revision.
4. **Approval status cannot be manufactured** (`status-integrity`), and **the gate cannot be removed from enforced Canaries** (`require-gate`).

The gate is a ClusterIP Service, never exposed outside the cluster. TLS between Flagger and the gate is not configured: inside the cluster the payload carries no secrets, and the answer is bound to live state.

### Threat model

| Threat | Actor | Mitigation | Residual |
|---|---|---|---|
| Forged approval call | any pod | NetworkPolicy; caller verification (403); answers from live state | a pod that can run as Flagger's ServiceAccount in Flagger's namespace is trusted (as trusted as Flagger itself) |
| Replayed or stale payload | Flagger or a verified caller | the payload's checksum and phase are not trusted; live revision and ledger decide; a replay for the just-promoted revision gets 409 | a verified caller can still trigger a fresh evaluation of the live revision, which is what Flagger itself would do |
| Abort a healthy rollout through `rollback` | any caller | 200 only for a definite enforce-mode refusal of the running revision | none known |
| Manufacture approval or ledger status | user with broad RBAC | `status-integrity` policy; RBAC; `Authorize` reads only the ledger | cluster-admin can remove the policies (documented) |
| Change a reserved revision | user, GitOps controller | `revision-lock` | multi-API-server informer lag (R31), narrowed by the probe and the re-read |
| Remove the gate from a Canary | Canary editor | `require-gate` | none in enforce namespaces |
| Self-grant break-glass | policy editor | `breakglass` policy: `requestedBy` = caller and RBAC on `breakglasses` | a user granted `breakglasses` is trusted for the namespaces of the grant |
| Permanent bypass | anyone | grants expire within 24 h of first observation; edited grants become Invalid | an expired grant still unlocks while CapacityOps is down (R33) |
| CapacityOps outage blocks production | — | only template changes of reserved targets and Canary gate removal are guarded; scaling, pods and recovery never are | new releases wait (fail closed) |
| Denial of service on the gate | in-cluster pods | NetworkPolicy; `--gate-max-in-flight` (503 when busy) | — |

## 6. Break-glass (D40) and recovery runbook

A grant is an entry in `CapacityPolicy.spec.breakGlass` (at most 16):

```yaml
spec:
  breakGlass:
    - name: inc-4711                 # DNS label, unique in the policy
      namespace: shop                # required scope
      workload: checkout             # optional: one Deployment; empty means the whole namespace
      reason: "INC-4711: hotfix for checkout 500s, approved by on-call lead"   # 10-1024 characters
      requestedBy: jane@example.com  # must equal the caller's user name
      expiresAt: "2026-12-13T18:00:00Z"
```

**Authorization.** The `breakglass` admission policy admits an added or changed grant only if `requestedBy` is the caller's user name and the caller may `create` the virtual resource `breakglasses.capacity.capacityops.io` in the grant's namespace. Bind the chart's `<release>-breakglass` ClusterRole with a RoleBinding in each namespace your on-call staff may unlock; they also need `patch` on `capacitypolicies`. An ordinary annotation on a workload unlocks nothing (E18).

**Lifetime.** The operator records each grant in `status.breakGlass` as `Active`, `Expired` or `Invalid` and emits `BreakGlassActive`, `BreakGlassExpired`, `BreakGlassInvalid`, `BreakGlassRemoved` and `BreakGlassUsed` events. A grant whose `expiresAt` is more than 24 h after first observation, or that is edited after it was observed, becomes `Invalid`. Expired and Invalid are final. The admission policies honour a grant unless its status says Expired or Invalid, so a grant works while CapacityOps is down (R33: it also stays usable past `expiresAt` until CapacityOps returns).

**What a grant does and does not do.** It lifts the revision lock and the gate requirement for its scope. It does not release reservations, approve releases or unlock other namespaces or workloads. A release whose target is changed under a grant is superseded and its reservation is released only once its pods are gone (`ReleaseSafe`). The API server's audit log records the grant used for each admitted change (`break-glass` audit annotation) when audit logging is enabled.

**Runbook: ship a fix while a release holds the lock.**
1. Confirm the lock is the blocker: the API server message names the policy and says "CapacityOps revision lock".
2. Prefer ending the release: let Flagger finish it, or let its analysis fail (Flagger then rolls back and the lock lifts once Green is gone). For a direct request, cancel it (`kubectl -n <ns> patch releaserequest <name> --type merge -p '{"spec":{"cancel":true}}'`).
3. If the fix cannot wait, add a grant as yourself (above), with the narrowest scope and the shortest expiry.
4. Apply the fix (kubectl or your GitOps pipeline). If Flagger manages the workload, the fix is a new revision: it goes through the gate normally.
5. Remove the grant when done (`kubectl patch capacitypolicy <policy> --type json -p '[{"op":"remove","path":"/spec/breakGlass/<index>"}]'`).

**Runbook: CapacityOps is down.** Running production is unaffected (scaling, recovery, primary rollbacks all work: E11). New Flagger releases wait. Template changes of reserved targets stay refused. To ship anyway, use a grant (step 3), or remove the chart's admission policies (`helm upgrade --set admission.enabled=false`), which removes every guardrail at once.

**Runbook: production needs capacity that a reservation holds.** CapacityOps never blocks pods or scaling; a reservation holds no quota. If quota itself is exhausted, recovery competes with every other pod under Kubernetes quota rules (E27). Free quota by ending or rolling back the release, or raise the quota.

## 7. High availability (D42)

- The chart runs two replicas with leader election. Controllers run on the leader; the gate runs on every replica behind the Service.
- Correctness never depends on leadership: every ledger write is a compare-and-swap on `resourceVersion` (D12). Two replicas answering concurrent gate calls cannot double-book (E13).
- The Deployment rolls with `maxUnavailable: 0`; a PodDisruptionBudget (`maxUnavailable: 1`) keeps one replica during voluntary disruptions; topology spread is soft (`ScheduleAnyway`) so a one-node cluster still schedules both replicas.
- Leader loss: controller-runtime exits on lost leadership; the pod restarts and another replica takes the Lease. Reservations are in the API server and survive (E12).
- Kubernetes API unavailable: decisions fail (503, "no rollback"), nothing is approved; the admission policies are in the API server and come back with it (API outage test).
- Resources: requests 10m CPU and 64 Mi, limits 500m and 256 Mi per replica.

## 8. Helm chart

`charts/capacityops` (chart 0.5.0, `kubeVersion: >=1.30.0-0` because ValidatingAdmissionPolicy is GA in 1.30). Configurable: replicas, image repository, tag or digest, pull policy, resources, security contexts, ServiceAccount, RBAC, leader election, logging, gate (port, concurrency, caller verification), NetworkPolicy, PDB, topology spread, node selector, tolerations, affinity, priority class, probes, metrics, and each admission policy (`admission.*`).

**Secure defaults.** Non-root (`runAsNonRoot`, no fixed `runAsUser`, so OpenShift's restricted SCC can assign an arbitrary UID), read-only root file system, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, no host namespaces, no service account token use beyond the API.

**CRD lifecycle.** The two CRDs are chart templates (not `crds/`), so `helm upgrade` upgrades them, and they carry `helm.sh/resource-policy: keep`, so `helm uninstall` never deletes them and never deletes ReleaseRequests or ledgers. CRD changes stay additive within `v1alpha1`; a breaking change needs a new version with conversion (architecture CAP-49). `crds.install: false` lets a platform team manage CRDs separately.

**Safe uninstall during active releases.**
1. `kubectl get releaserequests -A` and `kubectl get capacitypolicies` (`RESERVATIONS` column): see what is open.
2. Optional: let active releases finish, so Flagger does not wait on a gate that is going away.
3. `helm uninstall capacityops -n capacityops-system`. The admission policies and bindings are chart objects and are deleted with it: nothing is left that could block production (E25). Flagger Canaries that still call the gate will wait at `confirm-rollout`; remove the hooks or reinstall.
4. CRDs, policies, requests and ledgers remain. To remove CapacityOps completely, delete the CapacityPolicies first while the operator still runs (it removes its finalizer), then the CRDs. Deleting a policy without the operator leaves its finalizer (architecture R21, §6.9).

Reinstalling resumes from the ledger (E25).

## 9. Image

- One multi-stage Dockerfile; base images pinned by multi-platform digest; the builder cross-compiles (`--platform=$BUILDPLATFORM`), so the arm64 image builds without emulation. Runtime image: distroless static, non-root.
- CI builds `linux/amd64` and `linux/arm64` into one OCI image index (an archive, not pushed), exports per-platform archives with the same config digests, generates SPDX SBOMs (syft 1.57.2) and scans them (grype 0.122.1; the job fails on fixable High or Critical findings).
- Runtime verification: each platform's image is started on a Kind node of that architecture (GitHub-hosted `ubuntu-latest` and `ubuntu-24.04-arm`), installed with the chart, and must approve a direct ReleaseRequest and enforce its lock (E28, E29). Cross-compilation alone is not counted as verification.
- **Signing: evaluated, not done.** Keyless cosign signing needs a published image and `id-token: write`; nothing is published until the owner approves releases. The plan: sign the index digest with GitHub OIDC keyless signing and attach the SBOM as an attestation when publishing is approved.
- Nothing is published to a registry in Phase E.

## 10. OpenShift readiness

Kept: no fixed UID, no host access, no OpenShift API dependency; the admission policies are standard `admissionregistration.k8s.io/v1`; the image builds from overridable base images (disconnected mirrors). Not done: ClusterResourceQuota, SCC-specific testing, OpenShift GitOps testing. The revision lock reads every ledger regardless of namespace, so it already works for future multi-namespace quota domains.

## 11. Results

All Kind results below come from GitHub-hosted runners (one Kind job at a time, each under 30 minutes, image never pushed). The final run is **49196211214** on commit `92c9ab5`: all 9 jobs passed, 189 of 189 Kind checks. Its measurements are quoted below unless a row names an earlier run. envtest results are local (macOS arm64, k8s 1.37.0 test binaries). "Kind" means real Flagger 1.45.0, real controllers and real quota admission; "envtest" means a real API server and admission chain without controllers.

### 11.1 Defects found by the Phase E tests and fixed

| Found by | Defect | Fix |
|---|---|---|
| Kind E16.3/E16.4 | A replayed `confirm-rollout` from a verified caller, for the revision Flagger had just promoted, opened a new attempt with a reservation and a lock for a rollout that never starts | the gate answers 409 when the live revision's request is the latest promotion and `lastAppliedSpec == lastPromotedSpec` (§5) |
| Kind E25.8 | A request opened by the `rollback` hook for an unauthorized mid-rollout revision stayed queued after the hook made Flagger abort it, was approved later, and its unclaimed reservation then locked the target until the approval expired | a not-started Flagger request ends `Failed` (`CanaryFailed`) once the Canary failed after it was made (same second for requests made by the rollback hook, marked `capacityops.io/created-by-hook`); ending it releases the entry. This also resolves the Phase D limitation "a request queued by a mid-rollout refusal stays Queued until queueTimeout" |
| Kind API.3 (run 49159063503) | Not an operator defect: right after an API server start, the lock policy failed closed with "failed to find resource referenced by paramKind" | recorded as R38; the test now measures the window (0 s in run 49169601534) |
| envtest AT19, E20/E21 | test races (CRD still terminating; second-resolution timestamps) | test fixes |
| Kind E01.4, E01.6, E01.8, E12.2, E14.2, E23.2, K05 | test timing or test bugs (checked before CapacityOps released after Flagger's Succeeded; the race check stamped writes when kubectl returned, so a write admitted before the gate's 200 but returning 0.28 s after it looked late (run 49179294797; the only request in that window took its identity from the live target before the 200, and that identity was promoted), now it uses the send time; and the race wrote for a fixed 21 s, so in run 49187575627 Flagger's checks at 10 s intervals all saw the target change during evaluation (Superseded, 403) and the first 200 came after the writes stopped, leaving nothing for the lock to refuse; the writer now runs until the lock has refused 10 writes, at most 160; leader change racing a release end; shell helper inside `bash -c`; four policies, not three; next release started before the lock lifted) | test fixes |

Measured: the lock and reservation are released 4 s after Flagger reports `Succeeded` (2 s polling), once Green's pods are gone. GitOps changes in that window are refused and retried.

### 11.2 E01–E30

| ID | Expected | Actual | Evidence | Result |
|---|---|---|---|---|
| E01 | an incompatible V3 written during V2's analysis is refused before any pod of it exists | refused by `capacityops-revision-lock`; no FailedCreate; every Green pod ran the approved v6; race test: 40 writes racing the approval, 27 admitted before the gate's first 200 (15.5 s after the first write), 13 refused after it, none sent after it admitted, Flagger promoted exactly the last admitted revision (v8-r27) | Kind E01.1–E01.8; envtest E01/E09 | PASS |
| E02 | V2 completes while Flux retries V3 | Flux's apply of v3 refused 12 times while locked; Kustomization `Ready=False`; target stayed v2; v2 completed | Kind E02.0–E02.4 | PASS |
| E03 | V3 reconciles after V2 | Flux applied v3 after v2 ended, Flagger promoted it through the gate, one request per revision, no reservation left; direct path: v7 admitted after v6, queued (does not fit), corrected v7 promoted | Kind E03.1–E03.9; envtest E03 | PASS |
| E04 | production HPA scales during the lock | HPA desired 5, available 5, 5 s below desired, 0 FailedCreate, 0 HTTP errors in 149,952 requests (p99 1.5 ms), while the release was reserved and locked (Flagger alone: available 3 of 5, 115 s below desired, 16 FailedCreate); Flagger promoted afterwards | Kind HPA-C.1–C.6 (case C) | PASS |
| E05 | Flagger promotion not blocked | Flagger promoted v6 while the target was locked (the lock never matches the primary) | Kind E05.1; envtest | PASS |
| E06 | Flagger rollback not blocked; lock lifts when the failed release ends | with the lock in force, Flagger rolled back a failing v5; primary kept serving v4; request Failed (`CanaryFailed`); reservation released once Green was gone | Kind K05.1–K05.5; envtest E06 | PASS |
| E07 | direct kubectl updates cannot bypass | `set env`, `rollout restart`, `delete` all refused | Kind E07.1–E07.3 | PASS |
| E08 | label/annotation changes cannot bypass | pod-template label and annotation changes refused; Deployment metadata annotation allowed (starts no pods); manufactured status refused | Kind E08.1–E08.4 | PASS |
| E09 | concurrent admission requests | 200 only for the revision locked in place; envtest race and Kind E01 race | envtest E09; Kind E01.6–E01.8 | PASS |
| E10 | missing or stale parameters handled safely | lock confirmation configured without the policy: enforce approvals held (fail closed); no CapacityPolicy: nothing locked (`parameterNotFoundAction: Allow`) | envtest E10 | PASS (envtest) |
| E11 | operator unavailable during an active rollout | with CapacityOps scaled to 0: lock still refused a new revision; primary scaled to 3 and became Ready; a deleted production pod was replaced | Kind E11.0–E11.4 | PASS |
| E12 | leader failure with active reservations | new leader in 16 s; held reservations survived; all three releases completed; no leak or duplicate | Kind E12.1–E12.5 | PASS |
| E13 | multiple replicas, concurrent requests | three concurrent releases against room for two: exactly two approved, one queued, two ledger entries, both replicas answered gate calls, no FailedCreate | Kind E13.0–E13.5 | PASS |
| E14 | authorized Flagger webhook succeeds | v2 promoted; gate logged "Gate caller verified" | Kind E14.0–E14.2 | PASS |
| E15 | unauthorized pod cannot reach the gate | NetworkPolicy on: connection timed out (kindnet enforces it); Flagger-labelled pod with another ServiceAccount: 403; NetworkPolicy removed: unverified pod 403 | Kind E15.1–E15.3 | PASS |
| E16 | forged or replayed calls cannot authorize | forged confirm-promotion and rollback: 403; replay of the promoted revision: 409, no request, no reservation, no Green pod; unknown canary refused; users cannot create Flagger requests or remove the gate hooks | Kind E16.1–E16.8; envtest E16 (×3) | PASS |
| E17 | authorized break-glass | on-call user added a scoped, expiring grant with CapacityOps down; hotfix admitted; grant recorded Active with a `BreakGlassActive` Event; the locked release superseded, the hotfix went through the gate; no reservation left | Kind E17.1–E17.8; envtest | PASS |
| E18 | unauthorized break-glass refused | without `breakglasses` RBAC: refused; naming someone else as requester: refused; workload annotation: no bypass | Kind E18.1–E18.3; envtest | PASS |
| E19 | expired grant | marked Expired; no longer bypasses the lock | Kind E19.1–E19.3; envtest | PASS |
| E20 | audit mode never blocks | no lock (template change admitted mid-rollout), no reservation | Kind E20.1–E20.2; envtest | PASS |
| E21 | audit terminal states | promoted request Completed (not left Approved); replaced revision Superseded; also after a restart | Kind E21.1–E21.2; envtest | PASS |
| E22 | mid-rollout storage change | adding a writable mount of a shared RWO claim mid-rollout refused by the lock; after the release, the change was revalidated and refused by the storage preflight; no Green pod mounted the claim | Kind E22.1–E22.4; envtest E22 | PASS |
| E23 | Helm fresh install | deployed; four admission policies; CRDs carry `resource-policy: keep`; non-root, read-only root FS; a release completed | Kind E23.1–E23.5 | PASS |
| E24 | upgrade, failed upgrade, rollback | 3-replica change applied; upgrade to a missing image failed while old replicas served (`maxUnavailable: 0`) and releases stayed gated; `helm rollback` restored it; the in-flight release completed | Kind E24.1–E24.6 | PASS |
| E25 | uninstall without orphaned enforcement; reinstall | no policy or binding left; production changes admitted; CRDs, policies, requests and ledger kept; workloads untouched; reinstall resumed, the revision changed during the uninstall ended, ledger cleaned (the Canary ended Failed after the reinstall), no lock left | Kind E25.0–E25.9 | PASS |
| E26 | unmanaged namespaces unaffected | template change and delete admitted in an unmanaged namespace while e2e was locked; no request created; kube-system change admitted | Kind E26.1–E26.4; envtest E26 | PASS |
| E27 | production recovery with insufficient quota | production pod replaced with the quota fully used; primary rolled back | Kind E27.1–E27.2; envtest E27 | PASS |
| E28 | amd64 image runs | amd64 node ran the scanned image (config digest checked), both replicas Ready as non-root, leader elected, a direct release approved and locked, no panic | Kind E28.1–E28.8 | PASS |
| E29 | arm64 image runs | same on a native arm64 runner | Kind E29.1–E29.8 | PASS |
| E30 | repeated cycles, no leaks | 5 Kind cycles and 3 envtest cycles: each promoted, reservation released, lock lifted; one request per cycle | Kind E30.1–E30.7; envtest E30 | PASS |

### 11.3 Run summary

Run [49196211214](https://github.com/arikle-mishmipa/capacityops/actions/runs/49196211214) on `92c9ab5`, all jobs on GitHub-hosted runners, one Kind job at a time:

| Job | Checks | Result |
|---|---|---|
| Multi-platform image, SBOM, vulnerability scan | grype: no vulnerabilities on amd64 or arm64 | PASS |
| Image runtime on Kind (amd64) | 8/8 (E28) | PASS |
| Image runtime on Kind (arm64, native runner) | 8/8 (E29) | PASS |
| Flagger gate and revision lock | 61/61 | PASS |
| Production HPA, Flagger alone vs with CapacityOps | 15/15 | PASS |
| Gate security, break-glass, operator outage | 38/38 | PASS |
| HA, API server outage, rolling upgrade | 21/21 | PASS |
| Helm lifecycle and repeated cycles | 28/28 | PASS |
| FluxCD under the revision lock | 10/10 | PASS |

Image (built once, never pushed): index `sha256:ca8045ec…`; amd64 config `sha256:c34983ec…`, arm64 config `sha256:55680c3d…`; the runtime jobs checked that each node ran exactly that config digest.

Measurements from this run:
- lock and reservation released 4 s after Flagger reported Succeeded (2 s polling);
- E15: the intruder pod timed out with the NetworkPolicy on and got 403 from caller verification with it off; the impostor got 403; a replayed payload for the promoted revision got 409;
- E12: new leader 17 s after the leader was killed; both held reservations kept their owners;
- API server stopped for 45 s: the lock answered with its own message 0 s after the API server was ready (R38 window not observed in this run; seen once in run 49159063503);
- Flux: 11 reconciliation failures while locked, then the desired revision reconciled after the release ended (E02, E03);
- HPA comparison (case A Flagger alone / B queued / C locked during load): production available max 3 / 5 / 5, seconds below desired 115 / 5 / 5, FailedCreate 16 / 0 / 0, HTTP errors 0 in every case.

Three runs before this one failed on test defects only (E01.4, E01.6, E01.8, recorded in §11.1); the two product defects (replayed confirm-rollout, abandoned revision) were found by runs 49151341170 and 49169601534 and fixed in `e1df7a7` and `56581b9`.

