# CapacityOps project status

Last updated: 2026-12-13 · Current phase: **Phases A and B complete (local commits, not pushed); Phase C awaits approval**

CapacityOps does **not** yet protect production. It has a verified capacity calculation engine, but no reservation ledger, no release controller logic, no Flagger integration and no enforcement (see the roadmap).

## Roadmap

After Phase 1, the [architecture review](docs/reviews/architecture-review-2026-12.md) replaced the original Phases 2–8 with Phases A–G (approved 2026-12-13). The original phase numbers are shown for traceability.

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + measure Flagger under quota (Experiment A) | ✅ Complete |
| A | Architecture review, test-safety fixes, decisions recorded | ✅ Complete |
| B (2) | CRD contract corrections + pure capacity engine, checked against envtest admission | ✅ Complete |
| C (2–3) | Ledger in `CapacityPolicy.status`, reservations, queue, restart recovery (envtest) | ⏳ Not started |
| D (3) | Flagger lifecycle; spikes on Flagger recovery paths and placeholder pods (Kind in CI) | ⏳ |
| E (4–5) | Admission guardrails, break-glass, HA, RBAC, Helm, image CI | ⏳ |
| F (6) | Observability, all of T01–T25 automated, Experiments B/C | ⏳ |
| G (7–8) | Integration lab, GKE (approval and cost first), publication | ⏳ |

## Phase B: what was done

**What CapacityOps can and cannot do after Phase B.** It has a verified calculation engine. It still has no reservation ledger, no release controller logic, no Flagger gate and no enforcement, so it **does not protect production yet**.

### CRD contract (`api/v1alpha1`, regenerated with `make manifests generate`)
- `CapacityPolicy`:
  - `hpaProtection` (`None | NextScaleUp | MaxReplicas | FixedReplicas | Percentage`, default `NextScaleUp`) replaces `hpaHeadroom`.
  - `promotion.reserve` (default true) replaces the obsolete `surge` block (review F-07).
  - New `resources.ephemeralStorage`.
  - CEL rules: `replicas` only with `FixedReplicas` and required there; `percentage` only with `Percentage` and required there; `queueTimeout` ≥ 1s; `approvalTTL` between 1s and 24h; `maxConcurrentRollouts` ≤ 100.
- `ReleaseRequest` spec:
  - Every field is immutable after creation (CEL), except `cancel`, which can only go from false to true.
  - `revision` is now an optional label; the identity is computed.
  - New `expectedIdentity` (`sha256:<64 hex>`).
  - `replicas` maximum is 10000.
  - `source: Flagger` requires `flagger.canaryName`; the Flagger checksum is informational only.
- `ReleaseRequest` status:
  - `green`, `estimatedSurge` and `quotas` are replaced by `reasonCode`, `identity` (`revision`, `demandDigest`), `candidateReplicas`, `candidatePodCharge`, `stages[]`, `constraints[]` (per domain and resource: status, hard, used, reserved, headroom, required, remaining), `limitingConstraint` and `findings[]`.
  - New condition type `ReservationReleased`.
  - Printer columns `Identity` and `Limit` (wide).

### Capacity engine (`internal/capacity`, new, pure)
- `Evaluate(Input) Result` over a normalized snapshot. Formulas are in [architecture §5](docs/architecture.md#5-capacity-calculation-implemented-in-phase-b-internalcapacity).
- **Per-pod charge**, mirroring kube-apiserver v1.37 admission:
  - pod defaulting, LimitRange defaults and validation, RuntimeClass overhead;
  - sidecar-aware aggregation;
  - all quota resource names, including ephemeral storage, hugepages and extended resources.
- **Stages**: Candidate, Validation, Promotion, Rollback and Cleanup for BlueGreen; Promotion, Rollback and Cleanup for RollingUpdate. Green is sized at its actual starting replica count.
- **HPA protection**: all five modes, using the HPA controller's exact scale-up formulas. It respects `behavior`, `selectPolicy` (`Max`/`Min`/`Disabled`), `minReplicas` and `maxReplicas`.
- **Constraint domains**: platform-neutral (a domain may cover several namespaces). Overlapping domains are evaluated independently, never summed. Supported scopes: `Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass` (`In`/`NotIn`/`Exists`/`DoesNotExist`) and `CrossNamespacePodAffinity`. Anything else is `Unsupported`.
- **Structured, deterministic result**:
  - decision, reason code and message;
  - per-domain and per-resource numbers;
  - limiting constraint, available capacity and protected headroom;
  - stage demand;
  - findings: invalid input, unsupported items and stated assumptions. Every result says that an approval is about quota, not scheduling.
- **Fail closed**: invalid or incomplete input gives `Unknown`. Unsynced quota limits and missing usage give `Unknown`. Unmodeled scopes or resources, pod-level resources, DRA claims and conflicting LimitRange defaults give `Unsupported`. Pods admission would refuse give `Unsupported / AdmissionWouldReject`.
- **Release identity** (`RevisionIdentity`) and a separate demand digest.
- **Converters** without API calls: `FromResourceQuota`, `FromHPA`, `RuntimeClassOverheads`, `FlaggerStartReplicas` (measured Flagger rule), `PolicyFromSpec`. Also `PodCharged` and `CountsAsConsumed` for terminating pods.

### Defects found and fixed during Phase B
- A CEL rule referenced `self.mode` on a defaulted empty object, so the CRD failed to install. It now guards with `has()`.
- A prototype cache in the engine was impure and racy. It was replaced by explicit parameters.
- `FromResourceQuota` claimed that a limit only in `spec.hard` makes admission refuse pods. The v1.37 source and an envtest case show admission ignores such a limit until it is synced. The engine still answers `Unknown` (fail closed), with a corrected explanation.
- One HPA test expectation was wrong (10 × 1.1 is exactly 11 in float64). It was replaced with a real float case (25 × 1.12 → 29, where exact arithmetic gives 28), which the engine matches.
- A duplicated "admission would reject" phrase in rejection messages was fixed and is covered by a test.

## Phase B test results (executed 2026-12-13, macOS arm64, envtest k8s 1.37.0)

No Kind cluster, no Docker container and no existing cluster was used. Every envtest run started its own local etcd and kube-apiserver (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`) and stopped them afterwards.

| Test | Command | Result |
|---|---|---|
| Engine unit tests (31 tests, 199 cases incl. subtests) | `go test ./internal/capacity/` | PASS |
| CRD schema, defaults, CEL validation, immutability | `make test` (envtest) | PASS |
| Quota admission parity: 32 cases against the real admission chain | `make test` (envtest, `quota_parity_test.go`) | PASS |
| Whole envtest suite | `go test ./internal/controller/ -ginkgo.v` | PASS, 75 of 75 specs |
| Lab guard | `make test` → `test-lab` | PASS, 57 checks |
| Full suite | `make test` | PASS |
| Race detector | `make test-race` | PASS, no races |
| Lint (custom golangci-lint with logcheck) | `make lint` | PASS, 0 issues |
| Build | `make build` | PASS |
| e2e (Kind) | `make test-e2e` | NOT RUN (needs Kind; moved to GitHub Actions, D19) |

**Parity cases** (engine approvals = pods admission admits, same refusal category, same per-pod usage delta):
- **Quota dimensions**: CPU requests; the exact boundary; existing usage; zero available; memory requests and limits; CPU limits; ephemeral-storage requests and limits; plain `cpu`/`memory` names; `pods`; `count/pods`.
- **Overlapping quotas**: overlapping on the same resource, and on different resources.
- **Pod charge**: sidecar and init aggregation; RuntimeClass overhead; extended resource; hugepages.
- **LimitRange**: `defaultRequest`/`default`; `max` as default; a limit-only container.
- **Refusals**: `must specify`; LimitRange `max`; limit/request ratio; missing RuntimeClass; quota status without usage.
- **Scopes**: PriorityClass scope, pod outside and inside it; BestEffort scope with burstable and best-effort pods; `Terminating`/`NotTerminating`; `CrossNamespacePodAffinity`.
- **Intended difference**: one case documents that the engine is stricter than admission for a limit not yet synced to `status.hard`.

**What envtest cannot verify:** there is no kube-controller-manager and no scheduler.
- Quota status is written by the tests. A sync quota makes sure admission's informer has seen it.
- Usage is never released after deletion.
- Pods never terminate and are never scheduled.

So terminating-pod accounting, the Deployment, ReplicaSet and HPA controllers, and node scheduling are covered only by unit tests against the cited v1.37 source and by the Phase 1 Kind measurements. They are **not** verified real-cluster behaviour of CapacityOps.

**Coverage** (`make test`, `cover.out`): `internal/capacity` 96.4%, `internal/controller` 66.7%, `tests/utils` 28.5%, total 60.4% (`cmd` and `api` have no tests). The lowest engine functions are message helpers (`firstAdmissionReason` 42.9%) and LimitRange min/max helpers (62.5–75%); the decision paths themselves are covered.

**Local resource impact.** Memory was sampled every 3s with `memory_pressure` during every envtest run (53 samples): free memory was 35% before and **33% at the lowest**. envtest uses about 0.5–1 GB while it runs and nothing afterwards. No containers, clusters or Docker settings were touched, and no envtest processes were left running.

## Acceptance-test traceability (after Phase B)

"Engine" means the engine unit tests; "parity" means the envtest admission comparison. A requirement passes **fully** only when its end-to-end behaviour runs through the operator, and none does yet.

| Original # | Requirement | Engine / parity | End to end | Phase |
|---|---|---|---|---|
| 1 | Sufficient quota | PASS / PASS | NOT RUN | C |
| 2 | Insufficient CPU | PASS / PASS | NOT RUN | C |
| 3 | Insufficient memory | PASS / PASS | NOT RUN | C |
| 4 | Pod count exhausted | PASS / PASS | NOT RUN | C |
| 5 | No ResourceQuota | PASS / — | NOT RUN | C |
| 6 | Multiple ResourceQuotas | PASS / PASS | NOT RUN | C |
| 7 | Green fits, HPA headroom does not | PASS / — | NOT RUN | C |
| 8 | Green fits, promotion does not | PASS / — | NOT RUN | C |
| 9 | Concurrent requests | engine counts reservations: PASS; ledger CAS NOT RUN | NOT RUN | C |
| 10 | Duplicate webhook requests | identity determinism PASS | NOT RUN | D |
| 11 | Quota increase | `min(spec, status)` handling PASS | NOT RUN | C |
| 12 | Successful rollout | — | NOT RUN | D |
| 13 | Failed rollout and rollback | rollback and cleanup stage demand PASS | NOT RUN | D |
| 14 | Restart recovery | — | NOT RUN | C |
| 15 | Approval expiration | `approvalTTL` validation PASS | NOT RUN | C |
| 16 | Superseded revision | identity changes PASS | NOT RUN | C/D |
| 17 | Audit mode | default `audit` PASS | NOT RUN | C |
| 18 | Enforcement mode | — | NOT RUN | C |
| 19 | Without Flagger | engine has no Flagger dependency; direct RR validation PASS | NOT RUN | C |
| 20 | Unmanaged workload after approval | — | NOT RUN | C/E |
| 21 | Helm install and upgrade | — | NOT RUN | E |

| T# | Scenario | Phase B evidence | Status |
|---|---|---|---|
| T01 | Successful Blue/Green | engine `Fits` with full stage demand | engine PASS; scenario NOT RUN (D) |
| T02 | Insufficient CPU | engine + parity | PASS at engine level; scenario NOT RUN (D) |
| T03 | Insufficient memory | engine + parity | PASS at engine level; scenario NOT RUN (D) |
| T04 | Partial Green | engine requires all `N_g` pods before approval | engine PASS; prevention NOT RUN (D) |
| T05 | HPA scales during Green | headroom per protection mode | engine PASS; NOT RUN (D) |
| T06 | HPA starvation by quota | headroom makes the release `Insufficient` | engine PASS; NOT RUN (D) |
| T07 | Two concurrent deployments | reservations reduce capacity | engine PASS; ledger NOT RUN (C) |
| T08 | Capacity changes after approval | — | NOT RUN (C/D) |
| T09 | Restart with active reservations | — | NOT RUN (C) |
| T10 | Reservation expiry mid-deployment | — | NOT RUN (C) |
| T11 | Failed Flagger promotion | rollback and cleanup stages | engine PASS; NOT RUN (D) |
| T12 | Failed promotion leaves Green | cleanup stage holds `G + S` | engine PASS; NOT RUN (D) |
| T13 | New commit during deployment | identity changes with any template change | engine PASS; NOT RUN (D) |
| T14 | Rollback with insufficient capacity | rollback stage is reserved | engine PASS; NOT RUN (D) |
| T15 | Unrelated workload uses reserved capacity | — | NOT RUN (C/E) |
| T16 | Overlapping quotas | engine + parity | PASS at engine level |
| T17 | Terminating pods | `PodCharged` / `CountsAsConsumed` unit tests | engine PASS; envtest BLOCKED (pods never terminate); NOT RUN on a cluster |
| T18 | Deployment outside Flagger | RollingUpdate stage model | engine PASS; detection NOT RUN (E) |
| T19 | Operator down during HPA scaling | — | NOT RUN (E/F) |
| T20 | Audit mode does not interfere | — | NOT RUN (C) |
| T21 | Admission webhook unavailable | — | NOT RUN (E) |
| T22 | LimitRange defaults | engine + parity | PASS at engine level |
| T23 | Quota fits, no node | every result says quota ≠ scheduling | engine PASS; NOT RUN (G) |
| T24 | Production recovery during reservation | — | NOT RUN (E) |
| T25 | Concurrent reservations across replicas | — | NOT RUN (C) |

## Phase B known limitations
- The ledger, controller decisions, queue, expiry, the Flagger gate and enforcement do not exist. Nothing reads the cluster and calls the engine yet.
- Mutating admission webhooks that change pod resources are not detectable (assumption in every result).
- `NextScaleUp` protects one HPA step. Green HPA growth during analysis is not reserved. Both are stated in results.
- Pod-level resources, DRA claims, explicit pod overhead and conflicting LimitRange defaults are `Unsupported`.
- Object-count quotas other than pods are assumed not to be created by a release; `count/replicasets.apps` is `Unsupported`.
- The scaffolded `tests/e2e` still only checks the metrics endpoint.
- Breaking CRD change within `v1alpha1` (fields renamed or removed). No cluster has these CRDs installed, so no migration is needed.

## Proposed Phase C plan (not started; needs approval)

**Scope**
- **Ledger schema** in `CapacityPolicy.status`, as in architecture §6: entries keyed by owner UID, carrying identity, domain IDs, outstanding resources, scope, `approvedAt`, `expiresAt` and state. Writes are compare-and-swap on `resourceVersion` with bounded retries.
- **`internal/reservation`**:
  - a snapshot reader: uncached reads of quotas, LimitRanges, RuntimeClasses, HPAs, the target Deployment, ReplicaSets, and pods by selector;
  - `Admit`: engine, then ledger CAS, then RR status;
  - `Release`: `Releasing` until no pods remain.
- **ReleaseRequest controller for direct requests** (no Flagger):
  - phases `Requested`, `Queued`, `Approved`, `Expired`, `Cancelled`, `Superseded`;
  - binding to exactly one policy per namespace;
  - FIFO queue, `maxConcurrentRollouts`, `queueTimeout`, `approvalTTL`;
  - status filled from `Result`; conditions; events;
  - re-evaluation on quota, LimitRange and HPA changes;
  - `CapacityConflict` detection;
  - audit versus enforce outcome.
- **Crash recovery**: reconcile ledger against RR status (the table in architecture §6).

**Tests** (envtest only)
- Acceptance tests 1–9, 11, 14, 15, 17–20 at controller level.
- T07, T09, T10, T15, T20, and T25 (two managers racing the same policy; exactly one wins the CAS).
- A crash injected between the ledger write and the RR update.
- An idempotent re-run.

**Entry criteria**: Phase B committed; owner approval.

**Exit criteria**:
- All the above PASS.
- No approval without a ledger entry (property test).
- Lint, race detector and build green.
- Docs updated.

**Rollback**: revert the Phase C commit. CRD status fields are additive.

**Resources**: envtest only, about 1 GB extra memory at peak. No Docker or Kind.

**Recommended model**: Claude Opus. Concurrency and recovery correctness matter most here.

## Phase A: what was done
- **e2e safety (review F-01).** The scaffolded e2e suite no longer runs unless a dedicated cluster `capacityops-test-e2e[-suffix]` and a dedicated kubeconfig file are named explicitly (`tests/utils/safety.go`). Every `kubectl` call gets `--kubeconfig`/`--context`; child processes never see an inherited `KUBECONFIG`; `kind` refuses other cluster names. The Makefile e2e targets refuse other cluster names and write the e2e kubeconfig to `tests/e2e/out/` (git-ignored). The e2e suite was **not** run (it needs Kind).
- **envtest isolation.** `UseExistingCluster` is forced to false; `USE_EXISTING_CLUSTER=true` aborts the suite; `make test` sets `USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`. A spec checks that the API server has no nodes (a real cluster always has some).
- **Lab guard (review F-02).** `lab/kind/guard.sh` accepts only the cluster `capacityops`: exact cluster name before any `kind` call, a lab kubeconfig holding exactly the context `kind-capacityops`, a local endpoint, and an API server that reports exactly the node `capacityops-control-plane`. `make test-lab` runs `lab/kind/tests/guard_test.sh` without any cluster.
- **Decisions** D10–D20 recorded in [architecture §9](docs/architecture.md#9-key-decisions).
- **Sanitized review** published as `docs/reviews/architecture-review-2026-12.md`. The unsanitized original stays local and git-ignored.

## Phase A test results (executed 2026-12-13)

| Test | Command | Result |
|---|---|---|
| e2e target validation (13 cases) and command pinning | `go test ./tests/utils/` | PASS |
| e2e suite refuses without a dedicated target | `go test -tags e2e ./tests/e2e/` with no variables, and with `KIND_CLUSTER=kind` | PASS (refused before any command ran) |
| Lab guard | `make test-lab` | PASS, 57 checks |
| Lab guard against the other Kind clusters on the development machine (names not published) | `LAB_GUARD_EXTRA_REJECT=… bash lab/kind/tests/guard_test.sh` | PASS, 81 checks, all of them rejected |
| envtest isolation | `make test` (envtest specs) | PASS |
| Full suite | `make test` | PASS |

## Owner decisions (2026-12-13)
- Revised roadmap approved; Phase A before Phase B; only Phases A and B authorized.
- Approved: audit mode without a gate webhook (D10); block or abort an incompatible new revision mid-rollout while preserving production (D11); `CapacityPolicy.status` as the authoritative ledger with `resourceVersion` compare-and-swap (D12); two CRDs (D13); HPA protection modes with `NextScaleUp` default (D14); one policy per namespace with platform-neutral constraint domains (D15); GitHub Actions for future Kind tests, with resource, concurrency and time limits (D19).
- Placeholder pods: future isolated investigation only, no implementation and no pod permissions (D17).
- Git history is **not** rewritten. The stopped local lab container is left untouched.

## Phase 1: what was done
- `lab/kind`: one-node cluster `capacityops` with an isolated kubeconfig; Flagger chart and image 1.45.0 (`meshProvider=kubernetes`, no Prometheus/mesh); lab webhook recorder; watch-based recorder and report; experiments E1–E14; `run-all.sh`, `verify.py`, `down.sh`. All images pinned by digest.
- Results and evidence: [docs/experiments/phase1](docs/experiments/phase1/README.md).
- Architecture corrected from measurements: §3 (Flagger contract), §5.2/5.3 (formulas), §6 (identity, supersede, reservation release), §7 (audit mode), §10 (risks R1–R9), decisions D8–D9.
- No CapacityOps controller code was written. No GCP resources were created.
- Metrics Server (chart 3.14.0) was installed only inside E3 and E13 and uninstalled by them.

## Test results (actually executed)

| What | Result |
|---|---|
| E1–E13 on the first lab cluster | run; findings recorded; `verify.py` written from them |
| `down.sh` → `up.sh` → `run-all.sh` on a fresh cluster | ✅ `verify.py` 37/37 |
| E7 rerun (script fix) + E14 on that cluster | ✅ `verify.py` 42/42 over the full result set (E14 run once) |
| `make test`, `make lint`, `make build` after the Makefile change | ✅ envtest suite ok, 0 lint issues, build ok |

Mandatory acceptance tests 1–21: **none executed** (they need the operator; Phases 2–6). Phase 1 observations of related Flagger behaviour do not count as passing them.

## Key facts for the next implementer (do not re-research)
1. `confirm-rollout` `checksum` is **not** the release identity (previous revision after `Succeeded`/`Initialized`, new one after `Failed`, unchanged while `Waiting`). Hash the target pod template yourself.
2. No new gate call for a revision pushed during `Progressing`. A manifest with `replicas` creates Green pods with no gate call.
3. Green size: target `replicas` > 0, else primary replicas (no HPA), else HPA `minReplicas`; the HPA can then grow it to `maxReplicas`.
4. Promotion can need all `N_p` new pods at once (terminating pods stay charged). One refused create can stall it through ReplicaSet backoff.
5. Failed promotion leaves Green running. Release reservations by pods, not by phase.
6. `rollback` (abort, polled in `Progressing`) and `confirm-promotion` (hold) work as levers.

## Phase 1 decisions (resolved 2026-12-13)
- D9 conservative demand: `S` kept, `N_g` revised to Green's starting replicas (D14).
- Audit mode without a gate webhook: approved (D10).
- Enforce mode aborts unapproved mid-rollout revisions: approved, without touching production (D11).

## Defects found and fixed in Phase 1 (lab tooling)
- The watch recorder assumed pretty-printed JSON and captured nothing; the first baseline run was discarded.
- E7 exited non-zero on its own expected outcome; E12 created two revisions of the node-shortage Deployment. Both fixed and rerun.

## Defects from Phase 0, fixed in Phase 1
- Workstation-specific notes were moved out of `CLAUDE.md` into a git-ignored local file.
- Scaffolded Makefile targets used the current kubectl context. The Makefile now exports the lab kubeconfig.

## Open risks and unknowns
See architecture §10 (R1–R16). Also:
- Memory, limits, pod count, ephemeral storage, scoped and multiple quotas are now compared with real admission in envtest (Phase B), but not yet exercised through a rollout on a cluster.
- `trackedConfigs`-driven releases not exercised.
- Kind node is Kubernetes 1.34; client libraries are 0.37. No problem seen, but no operator ran yet.
- Quota scopes the engine models are evaluated (D16); other scopes are `Unsupported`. Mutating webhooks that change resources are undetectable.
- The scaffolded `tests/e2e` is guarded (Phase A) but still only checks the metrics endpoint; rewrite it in Phase D/E before relying on it.

## Architectural deviations from the brief
- None in scope. The calculation and identity rules written in Phase 0 were wrong in places and are corrected (above).

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- `3094768` docs: record Phase 0 CI results
- `69fd79a` Phase 1: Kind lab and measurements (CI: Tests run 48200416505 and Lint run 48200416469, both success)
- `d7d513b` docs: record Phase 1 CI results
- `b36f5ad` Phase A: test-safety fixes, approved decisions, sanitized review (local, **not pushed**)
- Phase B: CRD contract and capacity engine (local, **not pushed**; see `git log`)

## Rollback
Nothing from Phases A and B is pushed, and no cluster has the new CRDs installed.
- Undo Phase B only: `git revert <Phase B commit>` (or `git reset --hard b36f5ad` while unpushed).
- Undo Phases A and B: `git reset --hard d7d513b` while unpushed. The unsanitized local review file is git-ignored and is not affected.

## Next phase
Phase C: authoritative reservation ledger, release controller for direct ReleaseRequests, queue and restart recovery (plan above). Not started; needs owner approval.
