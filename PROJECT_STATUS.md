# CapacityOps project status

Last updated: 2026-12-13 · Current phase: **Phases A, B and C complete (local commits, not pushed); Phase D awaits approval**

CapacityOps does **not** yet protect production. It has a verified capacity engine, an authoritative reservation ledger and a release controller for directly submitted ReleaseRequests. It has no Flagger gate and no admission enforcement, and its reservations are logical: they hold no Kubernetes quota (see the roadmap).

## Roadmap

After Phase 1, the [architecture review](docs/reviews/architecture-review-2026-12.md) replaced the original Phases 2–8 with Phases A–G (approved 2026-12-13). The original phase numbers are shown for traceability.

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + measure Flagger under quota (Experiment A) | ✅ Complete |
| A | Architecture review, test-safety fixes, decisions recorded | ✅ Complete |
| B (2) | CRD contract corrections + pure capacity engine, checked against envtest admission | ✅ Complete |
| C (2–3) | Ledger in `CapacityPolicy.status`, reservations, queue, restart recovery (envtest) | ✅ Complete |
| D (3) | Flagger lifecycle; spikes on Flagger recovery paths and placeholder pods (Kind in CI) | ⏳ |
| E (4–5) | Admission guardrails, break-glass, HA, RBAC, Helm, image CI | ⏳ |
| F (6) | Observability, all of T01–T25 automated, Experiments B/C | ⏳ |
| G (7–8) | Integration lab, GKE (approval and cost first), publication | ⏳ |

## Phase C: what was done

**What CapacityOps can and cannot do after Phase C.**

It can:
- approve, queue, revoke, expire, cancel and supersede directly submitted ReleaseRequests;
- record every approval as a reservation in an authoritative ledger written with compare-and-swap;
- keep competing CapacityOps-managed releases from double-booking quota;
- recover from a crash at any step.

It does **not**:
- gate Flagger (Phase D);
- enforce anything at admission (Phase E);
- hold real quota. A reservation is logical: unmanaged workloads can still consume the capacity, and CapacityOps only detects and reports that.

It therefore **does not protect production yet**.

### Ledger and API (`api/v1alpha1`, regenerated)
- **`CapacityPolicy.status`**:
  - `reservations` is the ledger: a list keyed by `id`, at most 256 entries, with the fields in [architecture §6.1](docs/architecture.md#61-ledger-d12).
  - Also new: `reservationCount`, `conflictingNamespaces`, and the conditions `LedgerHealthy` and `NamespaceConflict`.
  - Printer column `Reservations`.
- **`ReleaseRequest.status`**:
  - `queuePosition` is new;
  - the reservation mirror gains `id`, `policy`, `state`, `peak` and `expiresAt`;
  - new reason codes (architecture §4);
  - printer columns `Queue` and `Reservation` (wide).

### Code
- **`internal/reservation`** (new):
  - `ledger.go` (pure): entry lookup across policies, the authorization rule `Authorize`, `ReleaseSafe`, outstanding refresh, queue order and position.
  - `binding.go`: one-policy-per-namespace resolution, failing closed.
  - `snapshot.go`: uncached snapshot loading (pods before quotas) and rollout observation without the request.
  - `store.go`: `Apply` (one compare-and-swap per decision, finalizer first, size bound, binding check after the write), `ApplyAll` (batched sweep) and `Retry` (bounded, jittered, recomputes every attempt). Test hooks simulate crashes.
- **`internal/capacity`**:
  - `accounting.go`: `Peak`, `Outstanding`, `AttributablePods`.
  - The result now carries attributable pod counts.
  - New finding `CandidateBeyondPlan`.
- **`internal/controller`**:
  - The ReleaseRequest controller was rewritten: state machine, queue, expiry, revocation, conflict reporting, audit and enforce outcomes.
  - New CapacityPolicy controller: policy status and the orphan and deletion sweeper.
  - Watches on quotas, LimitRanges, HPAs, Deployments, Namespaces, policies and queue neighbours.
- **`cmd/main.go`**: wires the store (uncached reader, CAS writer), the event recorder and the real clock.
- **RBAC** (generated): see architecture §8.
  - Removed: `releaserequests` create, update, patch and delete, and `releaserequests/finalizers`.
  - Added: `capacitypolicies` update and `capacitypolicies/finalizers` update, for the ledger finalizer only; RuntimeClass read; `events.k8s.io` create and patch.
  - No write on any workload.

### Defects found and fixed during Phase C
1. **Unplanned Green growth cancelled the promotion reservation (C24).** The fix caps the pods that may offset a reservation at the planned count (`attributablePods`, D25) and adds `CandidateBeyondPlan`.
2. **Premature release (C13b).** A `Releasing` entry with a rollout still running was withdrawn when its policy was deleted. Such entries are now kept until `ReleaseSafe`.
3. **Illegal transition `Deploying → Requested`** after a deleted policy's entry was released. Such a request now completes if the rollout finished, otherwise it waits.
4. **The sweeper made one compare-and-swap per entry.** Sweeping a full ledger took 52 s. It is now batched (D28) and takes 11 s.
5. **The deleting policy refused entry updates**, so entries could not be marked `Releasing`. In-place updates are now allowed; new entries are still refused.
6. **Test issues:**
   - usage was double-charged, because envtest's real quota admission already charges pods;
   - the API server defaults `spec.replicas` to 1;
   - several scenario expectations were wrong and were corrected against the arithmetic, not loosened.

## Phase C test results (executed 2026-12-13, macOS arm64, envtest k8s 1.37.0)

No Kind cluster, no Docker container and no existing cluster was used. Every envtest run started its own etcd and kube-apiserver (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`) and stopped them afterwards. No GitHub Actions run, no push.

| Test | Command | Result |
|---|---|---|
| Whole envtest suite (CRD schema and CEL validation, 32 admission parity cases, 38 Phase C specs, Phase A isolation checks) | `go test ./internal/... -v` | **PASS, 112 of 112 specs** |
| Phase C specs only | `go test ./internal/controller/ -ginkgo.focus "Phase C"` | PASS, 38 of 38 |
| Concurrency specs repeated (C01, C02, C03, C04, C13b, C22, T25), with the race detector | shell loop of 10 × `go test -race -count=1 ./internal/controller/ -ginkgo.focus '…'` (random seeds) | **PASS 10/10**, 0 data races. That is 80 C01 iterations and 30 two-manager T25 iterations. |
| Engine unit tests | `go test ./internal/capacity/` | PASS (31 tests, 200 runs including subtests) |
| Ledger unit tests | `go test ./internal/reservation/` | PASS (8 tests, 26 runs) |
| State-machine unit tests | `go test ./internal/controller/ -run 'TestTransition\|TestSetPhase'` | PASS |
| Lab guard | `make test` → `test-lab` | PASS, 57 checks |
| Full suite | `make test` | PASS |
| Race detector, whole suite | `make test-race` | PASS, no races |
| Lint | `make lint` | PASS, 0 issues; 11 findings in new code were fixed, no rule relaxed |
| Build | `make build` | PASS |
| e2e (Kind) | `make test-e2e` | NOT RUN (Kind belongs in GitHub Actions, D19) |

**Coverage.**
- Per package from `make test`: `internal/capacity` 96.3%, `internal/controller` 81.4%, `internal/reservation` 19.5% from its own unit tests.
- With all `internal` tests counted together (`-coverpkg=./internal/...`): `internal/capacity` 97.0%, `internal/controller` 82.1%, `internal/reservation` 80.8%, total 88.4%.
- `cmd` and `api` have no tests.

**Local resource impact.**
- Memory was sampled every 5 s with `memory_pressure` during all Phase C work (446 samples). Free memory was 35% at the start, **32% at the lowest** and 44% at the end.
- envtest used about 0.5–1 GB while running and nothing afterwards; no envtest process was left running.
- No container, cluster, Docker setting, kubeconfig or other project was touched. The stopped lab container was left alone.

### Concurrency and recovery tests C01–C25 (envtest: real kube-apiserver and etcd)

| ID | Test | Result |
|---|---|---|
| C01 | two requests that each fit alone but not together; 2 clients, 24 concurrent reconciles, 8 iterations per run | PASS: exactly one entry and one authorization every time |
| C02 | 6 requests in 3 namespaces under one policy, all fit, 2 clients concurrently | PASS: 6 entries, no duplicates |
| C03 | 10 concurrent and 5 repeated reconciles of one request | PASS: one entry; repeated reconciles write nothing (resourceVersions unchanged) |
| C04 | a rival entry written just before the CAS (forced 409) | PASS: re-read, recomputed, request `Queued` |
| C05 | crash after the ledger write, before the status write | PASS: the next reconcile completes the status; no duplicate |
| C06 | restart with 3 active reservations | PASS: nothing rewritten; authorization re-derived |
| C07 | cancellation of an unused reservation, also with a crash in between | PASS |
| C08 | expiry of an unused reservation at `approvalTTL` (fake clock), also with a crash in between | PASS |
| C09 | an active reservation past its TTL | PASS: kept, still authorized |
| C10 | queued request approved after a quota increase; C10b: a raise only in `spec.hard` is not counted until synced | PASS |
| C10/C07 (watch) | same, driven only by watches in a real manager; cancelling the holder admits the next request | PASS |
| C11 | forged `Approved` status without an entry; newer revision | PASS: not authorized; `Superseded` |
| C12 | request recreated with the same name, new UID | PASS: new entry; the sweeper releases the old one |
| C13 | policy changes: stricter HPA protection, switch to audit | PASS: unclaimed entry revoked, active one kept with `CapacityConflict`, the old generation authorizes nothing |
| C13b | policy deleted with an active reservation | PASS: finalizer holds the ledger; released after the pods are gone; request `Completed` |
| C14 | unmanaged pods consume reserved capacity | PASS: unclaimed approval revoked, active one flagged; the API server still admits the unmanaged pods (logical reservation) |
| C15 | audit mode | PASS: reported, never a ledger entry or finalizer |
| C16 | `Unknown`/`Unsupported` (unsynced limit, `count/replicasets.apps`, missing target) in enforce mode | PASS: never approved |
| C17 | CPU fits, memory does not | PASS: `Queued`, memory limiting |
| C18 | two overlapping quotas | PASS: each checked, the tighter limits |
| C19 | two policies select one namespace; binding change between write and re-check | PASS: no reservation; entry withdrawn |
| C20, C20b | strict FIFO, head-of-line blocking, queue timeout, cancellation of the head | PASS |
| C21 | reserved versus consumed as pods appear | PASS: used + outstanding constant (1500m) |
| C22 | concurrent cancellation and approval | PASS: always `Cancelled`, no entry |
| C23 | ledger bound (257th entry refused by the schema), full ledger, sweep | PASS: `LedgerFull`; 577,549 bytes at 256 entries; orphans swept in one CAS |
| C24 | Green HPA grows beyond the plan | PASS: promotion stays reserved (500m), `CandidateBeyondPlan`, `CapacityConflict` |
| C25 | RBAC with the generated roles and impersonated users | PASS: the operator does its job with `manager-role` only, but cannot create, delete, update or scale workloads or write request specs; a release author cannot write status or read policies; a policy editor cannot write the ledger |
| T25 | two managers at once, no leader election, 3 competing requests, 3 iterations per run | PASS: exactly one entry and authorization; stable for 3 s |

### Original acceptance tests and T01–T25 after Phase C

"Controller" means the envtest Phase C specs, in which a real API server applies quota admission, and the tests simulate the controller-manager.

| Original # | Requirement | Phase C evidence | Status |
|---|---|---|---|
| 1 | Sufficient quota | AT1/AT18 spec | **PASS (controller)** |
| 2 | Insufficient CPU | AT2 spec | **PASS (controller)** |
| 3 | Insufficient memory | C17 | **PASS (controller)** |
| 4 | Pod count exhausted | AT4 spec | **PASS (controller)** |
| 5 | No ResourceQuota | AT5 spec | **PASS (controller)** |
| 6 | Multiple ResourceQuotas | C18 | **PASS (controller)** |
| 7 | Green fits, HPA headroom does not | AT7/AT8 spec | **PASS (controller)** |
| 8 | Green fits, promotion does not | AT7/AT8 spec | **PASS (controller)** |
| 9 | Concurrent requests | C01, C02, T25 | **PASS (controller)** |
| 10 | Duplicate webhook requests | C03 covers duplicate reconciles; the webhook does not exist | NOT RUN (D) |
| 11 | Quota increase | C10, C10b, watch test | **PASS (controller)** |
| 12 | Successful rollout | direct-request completion (C13b, sweeper test); no Flagger | NOT RUN with Flagger (D) |
| 13 | Failed rollout and rollback | release only after pods are gone; Flagger phases not mapped | NOT RUN (D) |
| 14 | Restart recovery | C05, C06 | **PASS (controller)** |
| 15 | Approval expiration | C08, C09 | **PASS (controller)** |
| 16 | Superseded revision | C11 | **PASS (controller, direct)**; Flagger path NOT RUN (D) |
| 17 | Audit mode | C15 | **PASS (controller)** |
| 18 | Enforcement mode | AT1/AT18, C16 | **PASS (controller)** |
| 19 | Without Flagger | every Phase C spec runs without the Flagger CRD | **PASS (controller)**; adapter discovery NOT RUN (D) |
| 20 | Unmanaged workload after approval | C14 (detected and reported; not prevented) | **PASS (controller), detection only** |
| 21 | Helm install and upgrade | — | NOT RUN (E) |

| T# | Phase C evidence | Status |
|---|---|---|
| T01 | — (needs Flagger) | NOT RUN (D) |
| T02, T03 | AT2, C17 | PASS (controller) |
| T04 | engine requires all Green pods; no gate yet | NOT RUN (D) |
| T05, T06 | AT7/AT8, C13 | PASS (controller) |
| T07 | C01, C02, C21 | PASS (controller) |
| T08 | C13, C14 | PASS (controller) |
| T09 | C06 | PASS (controller) |
| T10 | C08 (unclaimed), C09 (active never expires) | PASS (controller) |
| T11–T14 | — | NOT RUN (D) |
| T15 | C14 | PASS (controller), detection only |
| T16 | C18 | PASS (controller) |
| T17 | unit tests only (`ledger_test.go` terminating case); envtest pods never terminate | engine/unit PASS; BLOCKED in envtest |
| T18 | — | NOT RUN (E) |
| T19 | design: no data-path dependency | NOT RUN (E/F) |
| T20 | C15 | PASS (controller) |
| T21 | — | NOT RUN (E) |
| T22 | engine + parity (Phase B) | PASS at engine level |
| T23 | — | NOT RUN (G) |
| T24 | — | NOT RUN (E) |
| T25 | T25 spec (two managers) | **PASS (controller)** |

## Phase C known limitations
- **Logical reservations only.** Unmanaged pods, manual scaling and HPAs can consume reserved capacity. This is detected (C14) and never prevented (layers 3–4, Phase E).
- **Direct requests are advisory (R17).** Nothing stops a Deployment from rolling out without approval, after expiry or after cancellation. The Flagger gate (Phase D) is the first point of control.
- **BlueGreen promotion counts twice (R18).** Promoted primary pods stay reserved until Phase D can attribute them. Success and rollback cannot be told apart without Flagger (D27).
- **Ledger cost (R13, R22).**
  - A full ledger of 256 entries is 577,549 bytes, and every write rewrites it.
  - Sweeping 256 orphaned entries takes about 11 s in envtest, mostly one request lookup and one workload observation per entry.
  - Head-of-line blocking can last up to `queueTimeout`.
- **One policy per namespace.** Overlapping selectors are not refused at creation; they fail closed with `PolicyConflict` (R20). Quota shared across namespaces under different policies is outside the model (§6.10).
- **Inherited limits.**
  - Mutating admission webhooks are invisible (R11).
  - `NextScaleUp` protects one step (R14).
  - Pod-level resources and DRA claims are `Unsupported` (R15).
  - Clock skew affects unclaimed expiry (R19).
  - A stuck ledger finalizer needs manual removal (R21).
- **envtest is not a cluster.** Pod creation is charged by the real quota admission plugin. Pod deletion, quota release, Deployment status, scheduling and termination are simulated by the tests. None of this is real-cluster evidence.
- The race detector and repeated runs found no race or double booking. They do not prove distributed correctness; that rests on the protocol in architecture §6.4 and the API server's compare-and-swap.

## Proposed Phase D plan (not started; needs approval)

**Scope: Flagger integration and rollout lifecycle protection.**
- **`internal/integrations/flagger`**:
  - `confirm-rollout` and `confirm-promotion` handlers;
  - each call creates or gets the ReleaseRequest for (Canary, computed revision), then answers from `reservation.Authorize` on fresh reads;
  - 200 only when authorized, non-2xx otherwise;
  - no long-held connections; idempotent for duplicate calls (AT10).
- **Dynamic Canary discovery.** Without the Flagger CRD the adapter stays off and direct requests keep working (AT19).
- **Canary lifecycle → ledger**:
  - claim the entry when Flagger starts the rollout;
  - map `Succeeded`, `Failed` and rollback to phases (AT12, AT13);
  - attribute promoted primary pods, ending the double count (R18, D25);
  - release only through `ReleaseSafe`, after Green is back to 0 and its pods are gone (E10).
- **Promotion re-check** at `confirm-promotion` (R7, R14): hold when the promotion stage no longer fits (E14b).
- **Mid-rollout revisions** (D11, R5): detect a new template during `Progressing` and abort through Flagger's `rollback` webhook in enforce mode. The primary is never touched.
- Webhook server on its own port behind a ClusterIP Service. The NetworkPolicy and the chart are Phase E.

**Tests**
- envtest: handlers against a real API server, with the pinned Flagger Canary CRD installed from a vendored YAML; duplicate and concurrent gate calls; restart between ledger write and HTTP answer.
- Kind in GitHub Actions (D19), with limits of one job, 30 minutes and one node: Experiments B and C (T01, T04, T11–T14).

**Entry criteria**
- Phase C approved.
- Owner decision on pushing commits, since Kind CI needs the branch on GitHub.

**Exit criteria**
- AT10, AT12, AT13, AT16 and AT19 PASS.
- T01, T04 and T11–T14 have Kind evidence from CI.
- No Phase C regression.

**Rollback**
- Revert the Phase D commit.
- Removing the webhooks from a Canary returns it to Flagger-only behaviour.

**Resources**
- Local: envtest only, about 1 GB.
- Kind runs only in GitHub Actions.

**Recommended model:** Claude Opus.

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

## Acceptance-test traceability (after Phase B; superseded by the Phase C tables above)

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
- *(Resolved in Phase C: the ledger, controller decisions, queue and expiry now exist. The Flagger gate and enforcement still do not.)*
- Mutating admission webhooks that change pod resources are not detectable (assumption in every result).
- `NextScaleUp` protects one HPA step. Green HPA growth during analysis is not reserved. Both are stated in results.
- Pod-level resources, DRA claims, explicit pod overhead and conflicting LimitRange defaults are `Unsupported`.
- Object-count quotas other than pods are assumed not to be created by a release; `count/replicasets.apps` is `Unsupported`.
- The scaffolded `tests/e2e` still only checks the metrics endpoint.
- Breaking CRD change within `v1alpha1` (fields renamed or removed). No cluster has these CRDs installed, so no migration is needed.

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
- Phases A and B approved; Phase C authorized (envtest only, local commit, no push).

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
See architecture §10 (R1–R22; R17–R22 are new in Phase C). Also:
- Memory, limits, pod count, ephemeral storage, scoped and multiple quotas are now compared with real admission in envtest (Phase B), but not yet exercised through a rollout on a cluster.
- `trackedConfigs`-driven releases not exercised.
- Kind node is Kubernetes 1.34; client libraries are 0.37. No problem seen, but no operator ran yet.
- Quota scopes the engine models are evaluated (D16); other scopes are `Unsupported`. Mutating webhooks that change resources are undetectable.
- The scaffolded `tests/e2e` is guarded (Phase A) but still only checks the metrics endpoint; rewrite it in Phase D/E before relying on it.

## Architectural deviations from the brief
- None in scope. The calculation and identity rules written in Phase 0 were wrong in places and are corrected (above).
- Phase C refinements to the approved design, all within D12–D20: one-policy-per-namespace enforced by protocol (D21); an entry state model with `Reserved`/`Active`/`Releasing` (D22, replacing `Active`/`Releasing`); no finalizer on ReleaseRequests (D23); attributable pods (D25); a batched sweep (D28). The ledger stays in `CapacityPolicy.status` with two CRDs, as approved.

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- `3094768` docs: record Phase 0 CI results
- `69fd79a` Phase 1: Kind lab and measurements (CI: Tests run 48200416505 and Lint run 48200416469, both success)
- `d7d513b` docs: record Phase 1 CI results
- `b36f5ad` Phase A: test-safety fixes, approved decisions, sanitized review (local, **not pushed**)
- `d01dab6` Phase B: CRD contract corrections and pure capacity engine (local, **not pushed**)
- Phase C: reservation ledger, release controller and crash recovery (local, **not pushed**; see `git log`)

## Rollback (non-destructive)
Nothing from Phases A–C is pushed, and no cluster has these CRDs installed. Prefer methods that keep history:
- **Undo Phase C, keep a record:** `git revert <Phase C commit>`. The ledger fields are additive status fields, so reverting needs no migration.
- **Keep Phase C aside and continue from Phase B:** `git switch -c phase-c-attempt` (keeps the work on a branch), then `git switch main` and `git revert <Phase C commit>`. Alternatively, continue on a new branch from `d01dab6`: `git switch -c next d01dab6`.
- **Inspect without changing anything:** `git worktree add ../capacityops-phase-b d01dab6`.
- If an installation ever exists: delete CapacityPolicies **before** uninstalling the operator, or the ledger finalizer will hold them (R21, architecture §6.9).

## Next phase
Phase D: Flagger integration and rollout lifecycle protection (plan above). Not started; needs owner approval.
