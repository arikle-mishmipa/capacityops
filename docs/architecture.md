# CapacityOps architecture

Status: **Phase B**. The capacity engine (§5) and the CRD contract are implemented and tested; reservations, the Flagger gate and enforcement are designed but not implemented (see [PROJECT_STATUS.md](../PROJECT_STATUS.md)). Section headings say which parts are implemented.

## 1. Problem

A Blue/Green rollout temporarily runs two full copies of an application. In a namespace bounded by `ResourceQuota`, Flagger scales up the Green (canary) Deployment without knowing whether the quota can hold it. When it cannot:

- Green pods fail quota admission (`exceeded quota` events on the ReplicaSet), so the rollout stalls until `progressDeadlineSeconds` expires and it is rolled back.
- Partially created Green pods consume the quota that the **production HPA** needs to scale out, so a release can degrade production.

PriorityClass and Cluster Autoscaler do not fix this:

- **Cluster Autoscaler** adds *nodes*. Quota is a *namespace* budget enforced at API admission, before scheduling. More nodes never admit a pod that exceeds quota.
- **PriorityClass and preemption** act in the *scheduler*, on pods that were already admitted. They cannot make room under a quota. A ResourceQuota `scopeSelector` on PriorityClass can partition quota, but it cannot arbitrate between a release and production scale-out inside the same budget.

CapacityOps answers one question before a release starts: *will this release's peak demand fit the namespace quota, after protecting production HPA growth and other approved releases?*

## 2. Components

```mermaid
flowchart LR
  subgraph cluster[Kubernetes cluster]
    API[(API server)]
    subgraph op[CapacityOps Deployment]
      WH[Flagger webhook adapter<br/>internal/integrations/flagger]
      RC[ReleaseRequest controller<br/>internal/controller]
      ADM[Admission decider<br/>ledger CAS on CapacityPolicy.status<br/>internal/reservation]
      CE[Capacity engine<br/>pure functions<br/>internal/capacity]
    end
    FL[Flagger optional]
  end
  FL -- "POST confirm-rollout<br/>(ClusterIP only)" --> WH
  WH -- create/get ReleaseRequest --> API
  WH --> ADM
  RC --> ADM
  ADM --> CE
  ADM -- "read Quota, LimitRange, Deploy, RS, Pods, HPA<br/>(uncached for decisions)" --> API
  ADM -- "CAS ledger entry, then RR status" --> API
  RC -- "watch Canary (dynamic, if CRD exists)<br/>watch ResourceQuota, RR" --> API
```

| Package | Responsibility |
|---|---|
| `api/v1alpha1` | `CapacityPolicy` (cluster) and `ReleaseRequest` (namespaced) CRDs |
| `internal/capacity` | **Implemented.** Pure calculation over a normalized snapshot: per-pod quota charge, rollout stages, HPA protection, constraint-domain fit, structured decision, release identity. No API calls. |
| `internal/reservation` | *(Phase C)* Admission decisions: reads a snapshot, calls the engine, writes the ledger with CAS, then the RR status |
| `internal/controller` | Lifecycle state machine, queue re-evaluation, expiry, rollout monitoring |
| `internal/integrations/flagger` | HTTP confirm-rollout handler, Canary status mapping, dynamic CRD discovery |
| `cmd` | Manager wiring, leader election, probes, metrics |

## 3. Flagger contract (v1.45.0: source, docs and Phase 1 measurements)

Source read at tag `v1.45.0` (`pkg/controller/scheduler.go`, `scheduler_hooks.go`, `webhook.go`, `pkg/canary/{deployment_controller,deployment_ready,status,spec}.go`, `pkg/router/factory.go`). Evidence: [experiments/phase1](experiments/phase1/README.md).

**The gate**

- `confirm-rollout` is called before Green is scaled up from zero. Request: `POST {name, namespace, phase, checksum, metadata?}`. Status ≤ 202 approves.
- A refusal puts the canary in `Waiting`. Flagger calls again every analysis `interval` (measured 10.0s at `interval: 10s`), with no timeout: `progressDeadlineSeconds` is not evaluated while waiting (held 250s with a 60s deadline). Only the first refusal emits a `Halt` event.
- An unreachable webhook behaves like a refusal.

**What the gate does not do**

- **`checksum` is not the release identity.** It hashes `status.lastAppliedSpec`, which Flagger updates *after* approval. After `Initialized` or `Succeeded`, the gate sends the **previous** revision's checksum. After `Failed`, it sends the new one. It does not change when the revision changes while `Waiting`. Later hooks (`pre-rollout` onwards) carry the in-flight revision's checksum.
- **No second gate for a mid-rollout revision.** A template change during `Progressing` restarts analysis without calling `confirm-rollout`. The target Deployment rolls to the new pods by itself, before Flagger notices.
- **A manifest with `spec.replicas` bypasses the gate.** Re-applying it scales the target up immediately, before any webhook, and the pods stay while the gate refuses. Managed targets must omit `replicas`.

**Green size** (`ScaleFromZero`)

1. `target.spec.replicas` if already > 0;
2. else, without `autoscalerRef`: the live `<target>-primary` replicas;
3. else the HPA `minReplicas` if > 1, otherwise 1.

With an `autoscalerRef`, the target's HPA is live while Green runs and can grow it to `maxReplicas` (measured 1 → 4).

**Promotion and failure**

- Success: `Progressing` → (`confirm-promotion`) → `Promoting` (primary rolls) → `Finalising` → `Succeeded`, then Green scales to 0. Quota is released a few seconds *after* the phase changes.
- Failed analysis or progress deadline: Green is scaled to 0, phase `Failed`.
- **Failed promotion** (primary rollout exceeds the Deployment's `progressDeadlineSeconds`, default 600s): phase `Failed` and **Green keeps running**. On the kubernetes provider the router is a no-op, so traffic stays on the partly rolled primary.

**Levers available to CapacityOps** (measured, E14)

- `rollback` is polled every interval during `Progressing` (never seen during `Waiting`). Returning ≤ 202 aborts and removes Green.
- `confirm-promotion` refused holds the rollout in `WaitingPromotion` without touching the primary. It is re-polled every second interval and sends `phase: Progressing`.

**Failure to progress**

- While the primary is not fully updated, Flagger halts analysis. If a production HPA is blocked by quota within `maxUnavailable`, the primary stays "available", the halt never times out, and Green keeps the quota that production needs.

## 4. Release lifecycle

```mermaid
stateDiagram-v2
  [*] --> Requested
  Requested --> Approved: fits (or audit mode)
  Requested --> Queued: enforce & (insufficient | unknown | unsupported | concurrency limit)
  Queued --> Approved: re-evaluation fits (FIFO per namespace)
  Queued --> Failed: queueTimeout
  Approved --> Deploying: rollout observed (Canary Progressing / Deployment updating)
  Approved --> Expired: approvalTTL elapsed without rollout start
  Approved --> Queued: re-evaluation at gate time no longer fits
  Deploying --> Completed: Canary Succeeded / Deployment rollout complete
  Deploying --> Failed: Canary Failed (rollback) / ProgressDeadlineExceeded
  Requested --> Superseded: newer revision for same target
  Queued --> Superseded
  Approved --> Superseded
  Requested --> Cancelled: spec.cancel
  Queued --> Cancelled
  Approved --> Cancelled
  Completed --> [*]
  Failed --> [*]
  Expired --> [*]
  Cancelled --> [*]
  Superseded --> [*]
```

`Approved` and `Deploying` hold a reservation. A terminal phase releases it only once no pods of the release remain (§6). An `Expired` request for a revision Flagger asks about again is reset to `Requested` and re-evaluated, so it does not reuse the old reservation.

## 5. Capacity calculation *(implemented in Phase B: `internal/capacity`)*

The engine is a pure function, `capacity.Evaluate(Input) Result`. It reads no clock, makes no API or network calls and writes nothing. Its input is a normalized snapshot: the release, constraint domains, LimitRanges, RuntimeClass overheads, protected workloads and other releases' reservations. Converters build that snapshot from API objects without calling the API: `FromResourceQuota`, `FromHPA`, `RuntimeClassOverheads`, `FlaggerStartReplicas` and `PolicyFromSpec`. Whoever calls the engine (the Phase C controller) is responsible for reading a consistent snapshot. Output slices are sorted, so equal input gives byte-identical output whatever the input order (tested by shuffling).

All arithmetic uses `resource.Quantity`, exactly (no floats, except where the HPA controller itself uses them, §5.3). No live CPU or memory metrics are used, only the declared requests and limits that quota admission sees.

### 5.1 Per-pod quota charge `P(template)`

The engine mirrors the admission chain of kube-apiserver v1.37, in its order:

1. **Pod defaulting** (at decode, before admission): a container with a limit but no request gets request = limit.
2. **LimitRanger defaults** (`Container` items): missing limits come from `default`, missing requests from `defaultRequest`. The API server defaults LimitRange items when they are stored: `max` becomes `default` when `default` is unset, and `default` becomes `defaultRequest`. Within one LimitRange the last item wins. The order between several LimitRanges is undefined, so conflicting defaults are `Unsupported`.
3. **LimitRanger validation**: `min`, `max` and `maxLimitRequestRatio` per container and init container, and `Pod` items on the aggregate. A violation is `AdmissionWouldReject`. So is a request above its limit.
4. **RuntimeClass**: a missing class is `AdmissionWouldReject`. Its `overhead.podFixed` is added to the pod's requests, and to its limits only for resources that have a non-zero limit. An explicit `spec.overhead` in a template is `Unsupported`.
5. **Aggregation**, sidecar-aware, as `component-helpers` `PodRequests`/`PodLimits` do it:
   - `app = Σ containers + Σ sidecars` (sidecars are init containers with `restartPolicy: Always`);
   - `init_i = request_i + Σ sidecars declared before i`;
   - `P = max(app, max_i init_i) + overhead`.
6. **Quota resource names**, as the quota pod evaluator charges them:
   - `cpu` = `requests.cpu`, and the same for `memory` and `ephemeral-storage`;
   - `limits.*`;
   - `hugepages-<size>` and `requests.hugepages-<size>`;
   - `requests.<extended resource>`;
   - `pods` = `count/pods` = 1.
7. **Not modeled, so `Unsupported`**: pod-level resources (`spec.resources`) and DRA resource claims.

Quota scopes use these pod attributes:
- `BestEffort`: no container has a positive CPU or memory request or limit.
- `Terminating`: `activeDeadlineSeconds` is set.
- the PriorityClass name.
- `CrossNamespacePodAffinity`: any affinity term names other namespaces or has a namespace selector.

A quota with a CPU or memory resource requires every container to set it; otherwise admission answers `must specify`. The engine reports that as `AdmissionWouldReject`, naming the container.

### 5.2 Rollout stages

Notation:
- `P_new`: the charge of one new-template pod.
- `N_g`: Green's **actual starting** replica count (D14). For Flagger, `FlaggerStartReplicas` gives the measured rule (E8, E13): the target's `spec.replicas` if it is above 0; otherwise the primary's replicas when there is no HPA; otherwise `max(HPA minReplicas, 1)`.
- `N_p`: live production replicas.
- `h`: protected growth of production (§5.3).

| Stage | BlueGreen (Flagger kubernetes provider) | RollingUpdate |
|---|---|---|
| Candidate | `G = N_g × P_new` | — |
| Validation | `G` (Green HPA growth during analysis is **not** reserved; reported as an assumption) | — |
| Promotion | `G + S`, `S = (N_p + h) × P_new` | `S` |
| Rollback | `G + S` | `S` |
| Cleanup | `G + S` (creates nothing; charges stay until replaced pods are gone) | `S` |

`Required = max over reserved stages − (existing new-template pods × P_new)`, floored at zero. Pods of the new template that already exist are already in `status.used`, so they are not counted again. With `promotion.reserve: false`, only Candidate and Validation are reserved, and the result carries the assumption `PromotionNotReserved`.

Every stage's demand is in `Result.Stages`, reserved or not. A later re-check (for example at `confirm-promotion`, Phase D) can therefore revalidate one stage without recomputing the plan.

**Why `S` is the full production size, not `maxSurge`.** Old pods stay charged to quota until they are gone, while the Deployment controller already counts them as removed. Measured peaks were baseline + Green + `N_p` new pods (E1, E4, E8b). A refused pod create is also expensive: the ReplicaSet controller backs off exponentially (E10b).

**Rollback.** A rollback after promotion brings back the previous template while the new pods are still charged, so it is bounded by the promotion peak. That holds if the pods of an interrupted promotion have terminated; the result says so (`RollbackAfterInterruptedPromotion`). An abort before promotion only removes Green and adds nothing.

### 5.3 Production HPA protection (D14)

For an HPA-managed workload, the variables are:
- `c`: current replicas;
- `m`: `minReplicas`, treated as at least 1;
- `M`: `maxReplicas`.

The protected growth `h` (in pods) is:

| Mode | `h` |
|---|---|
| any mode, `c < m` | at least `m − c` (the HPA goes to `minReplicas` at once, even with scale-up disabled) |
| scale-up `selectPolicy: Disabled` | `max(0, m − c)` |
| `None` | `max(0, m − c)` |
| `NextScaleUp` (default) | `min(max(L, m), M) − c`, where `L` is the HPA controller's next scale-up limit: without `spec.behavior`, `max(2c, 4)`; with it, per policy `Pods: c + v` and `Percent: ceil(c × (1 + v/100))` computed in float64 like the controller, combined by `selectPolicy` (`Max` or `Min`) |
| `MaxReplicas` | `M − c` |
| `FixedReplicas: n` | `min(n, M − c)` |
| `Percentage: p` | `min(ceil(c × p / 100), M − c)` |
| `c = 0` | 0 (the HPA does not scale up from zero) |

Per-pod charge:
- For the release's own production workload it is `max(P_old, P_new)` per resource, because it may grow with either template during promotion.
- For other protected workloads it is their own template's charge.

That workload's `h` also enlarges `S` (§5.2), since the grown production must be replaced as well.

**`NextScaleUp` is limited protection, not a guarantee.** It reserves one scale-up step from the current size and assumes no scale-up already happened in the HPA's current period, which gives the largest step. During a long rollout production may need more than one step, and nothing guarantees growth to `maxReplicas`.

| Mode | Production protection | Releases queued | Idle quota |
|---|---|---|---|
| `None` | none beyond `minReplicas` | fewest | least |
| `NextScaleUp` | one HPA step | few | low |
| `Percentage` / `FixedReplicas` | as configured | medium | medium |
| `MaxReplicas` | full HPA range | most | most |

### 5.4 Constraint domains and the fit test

A **constraint domain** is platform-neutral (D15). Its fields are kind, name, the namespaces whose pods it charges, `hard`, `used`, unsynced limits, and scopes.

- A `ResourceQuota` becomes a domain covering its own namespace, with `hard = min(spec.hard, status.hard)` per resource.
  - Admission enforces `status.hard` only (verified in source and in envtest), so a raised limit counts only once it is synced, and a lowered limit counts at once.
  - A limit that is in `spec.hard` but not yet in `status.hard` is *unsynced*. Admission does not enforce it yet, but its usage is unknown, so the engine answers `Unknown` until the quota controller syncs it. This is deliberately stricter than admission (envtest: "is stricter than admission while a new limit is not yet synced").
- An OpenShift `ClusterResourceQuota` will become a domain covering several namespaces (§11.2).

For every domain that covers the release namespace and whose scopes match the new pods, and every resource in its `hard`:

```
Remaining = Hard − Used − Reserved − Headroom − Required   ≥ 0 to fit
```

- `Used` is `status.used`. It already includes running and terminating pods.
- `Reserved` is the sum of other releases' outstanding reservations in namespaces the domain covers, if their pod scope matches the domain. A reservation of unknown scope counts everywhere, because counting twice is safe and never counting is not.
- `Headroom` comes from protected workloads in covered namespaces whose pods match the domain's scopes.
- Domains are evaluated **independently and never summed**: each must fit on its own.
  - `Available` is the minimum over domains, per resource.
  - `ProtectedHeadroom` is the maximum.
  - `Limiting` is the entry with the smallest `Remaining / Hard`. A tie goes to the first domain, then the first resource name.

Each domain and resource pair gets one status:

| Status | When |
|---|---|
| `Evaluated` | the formula above was applied |
| `NotAffected` | the domain's scopes do not match the new pods, or the resource counts objects the release does not create (`services`, `count/configmaps`, …; reported as an assumption) |
| `SkippedByPolicy` | the policy disables that dimension (`resources.cpu`, `memory`, `ephemeralStorage`, `pods`, `limits`) |
| `Unsupported` | an unknown scope or operator, `count/replicasets.apps` (a rollout creates ReplicaSets), a resource the engine does not model, or a value admission would require (`must specify`) |
| `Unknown` | an unsynced limit, or `status.used` lacks the resource (admission refuses with "status unknown") |

### 5.5 Decision (fail closed)

The first matching row wins:

| # | Condition | Decision / reason |
|---|---|---|
| 1 | input invalid: negative quantity, missing namespace, unknown strategy or mode, BlueGreen with no Green replicas, an impossible HPA, … | `Unknown` / `InvalidInput` |
| 2 | admission would reject the new pods (LimitRange, missing RuntimeClass, request above limit, `must specify`) | `Unsupported` / `AdmissionWouldReject` |
| 3 | an `Evaluated` entry does not fit | `Insufficient` / `InsufficientQuota` |
| 4 | an entry is `Unknown` | `Unknown` / `QuotaStatusUnknown` |
| 5 | an entry is `Unsupported`, or the pods cannot be modeled | `Unsupported` / `UnsupportedConstraint` |
| 6 | no entry was evaluated | `Fits` / `NoQuota` |
| 7 | otherwise | `Fits` / `CapacityAvailable` |

Every result carries structured **findings** (kind `Invalid`, `Unsupported`, `Assumption` or `Info`, with a stable code). These are always present:
- `QuotaOnlyNotScheduling`
- `NoResourceMutatingWebhooks`
- `TerminatingPodsStayCharged`
- `RollbackAfterInterruptedPromotion` (BlueGreen only)

Others appear when they apply, for example `HPANoRecentScaleEvents`, `CandidateHPAGrowthNotReserved`, `PromotionNotReserved` and `ObjectCountNotCreated`. Nothing unsupported is silently ignored. Every `Unsupported` or `Unknown` entry becomes a finding.

### 5.6 Terminating pods

Quota charges a pod until it reaches a terminal phase (`Succeeded`/`Failed`), or until its deletion timestamp plus grace period has passed (quota pod evaluator `QuotaV1Pod`). Phase 1 E1 measured the effect. The engine uses `status.used`, so terminating pods are always included. When the controller counts a release's own pods to reduce its outstanding reservation, `CountsAsConsumed` excludes terminating pods, while `PodCharged` mirrors the quota rule. A terminating pod is therefore counted in `Used` and still reserved. That counts twice, which is safe, and never zero times.

### 5.7 Release identity (D20)

- `Revision` is `sha256:<hex>` of the canonical JSON of:
  - the pod template, without the `pod-template-hash` label and `creationTimestamp`;
  - the Deployment strategy;
  - whether `spec.replicas` is set;
  - tracked configuration (kind, name, content digest), sorted.

  Quantities encode canonically, so `1000m` and `1` hash the same, and any change that alters what runs alters the hash.
- `DemandDigest` hashes the effective per-pod charges, the scope attributes, the replica counts and the strategy. It detects a demand change (for example a new LimitRange default) for an unchanged revision.
- The ReleaseRequest spec is immutable after creation (CEL), except `cancel`, which can only go from false to true.

### 5.8 Quota is not scheduling

The engine never reads nodes. `Fits` means *namespace quota admission would accept the release's pods, given the snapshot and the stated assumptions*. It does **not** mean the pods will be scheduled. Physical capacity (nodes, autoscaler limits, affinity, topology, volumes, IPs) is a separate, future layer (§11.5), and the two answers are never combined into one decision.

### 5.9 Verification

- **Unit tests** (`internal/capacity`, 31 tests, 199 cases) cover the formulas, every protection mode, the HPA scale-up limit (including a float rounding case where exact arithmetic would differ from the controller), scopes, identity, determinism, invalid input and fail-closed paths.
- **Admission parity** (`internal/controller/quota_parity_test.go`, 32 cases) runs against the real kube-apiserver v1.37 admission chain in envtest:
  - It compares the pods admission admits with the pods the engine approves.
  - It compares the error category on the first refusal.
  - It compares the usage admission adds for one pod with the engine's charge.
  - envtest has no controller-manager and no scheduler, so quota status is written by the test. A sync quota makes sure admission's informer has seen it.
- **What parity cannot verify:**
  - terminating-pod accounting (no pod ever terminates in envtest);
  - usage release after deletion;
  - the quota controller's resync;
  - the Deployment and ReplicaSet controllers;
  - the HPA controller.

  These rest on unit tests, the cited source, and the Phase 1 measurements on Kind.

## 6. Reservations and concurrency *(design approved; ledger implemented in Phase C)*

Section 11.1 separates the four layers: calculation (§5), logical reservation (this section), admission validation and enforcement.

- **Authoritative ledger (D12).** Reservations live in `CapacityPolicy.status`. Every change is a compare-and-swap: an update that carries the policy's `resourceVersion`. On conflict the decider re-reads the policy and the namespace, re-runs the engine and tries again. Leader election stays, but only to avoid wasted work; correctness does not depend on it, because a second decider loses the CAS.
- **Ledger schema** (added in Phase C). Each entry holds:
  - the owner (ReleaseRequest namespace, name and UID);
  - the release identity (revision and demand digest);
  - the domains it applies to;
  - the outstanding resources and pod scope;
  - `approvedAt` and `expiresAt`;
  - a state: `Active` or `Releasing`.

  Entries are bounded by `maxConcurrentRollouts` × namespaces. Status size and write contention on one policy object are a recorded risk (R13).
- **Admission order** (one decision):
  1. Read the policy (`resourceVersion` *v*) and the namespace snapshot.
  2. Evaluate with the ledger's other entries as `Reservations`.
  3. Write the ledger entry with CAS on *v*.
  4. Only then set the ReleaseRequest to `Approved`.
  5. Only then answer the gate with HTTP 200.
- **The ledger authorizes, the ReleaseRequest reports.** A gate call returns 200 only if the ledger holds an `Active`, unexpired entry whose identity matches the ReleaseRequest. An `Approved` phase without that entry authorizes nothing, and the request is re-evaluated.
- **Crash recovery.** Restart needs no in-memory state:

  | Crash point | State after restart | Recovery |
  |---|---|---|
  | after the ledger write, before the RR status update | entry exists, RR not `Approved` | reconcile completes the RR status if the entry is valid and the identity matches; otherwise it removes the entry. The gate gets 200 only after that. |
  | after the RR update, before the HTTP answer | both written | Flagger retries; the same revision gets the same answer (idempotent) |
  | ledger write lost (conflict) but RR set by mistake | RR `Approved`, no entry | not authorized; re-evaluated |
  | RR deleted | orphan entry | entry removed once no pods of the release remain |

- **Releasing a reservation (R2).** A terminal phase moves the entry to `Releasing`, and it is only removed when the target has no replicas and no pods of the release remain. Supersede and failure are handled the same way: a failed promotion leaves Green running (E10).
- **Outstanding amount.** `Required − Consumed`. `Consumed` counts the release's own non-terminating new-template pods (§5.6), so a reservation moves into `status.used` as pods appear and is never counted twice.
- **Queue.** FIFO per namespace by `queuedAt`, with no backfill, so large releases are not starved. `maxConcurrentRollouts` counts active ledger entries. `queueTimeout` ends waiting.
- **Re-evaluation triggers.** ResourceQuota, LimitRange, HPA, ReleaseRequest, Canary and target Deployment changes, plus a periodic requeue. Pods are listed by selector during a decision, not watched cluster-wide.
- **Honesty.** Reservations are *logical*. They do not stop unmanaged workloads, manual scaling or other controllers from consuming quota. When `Used + Reserved` exceeds `Hard` for an approved release, CapacityOps reports `CapacityConflict` and a Warning event. It never evicts, scales or edits workloads or quotas. Only enforcement layers can close that gap (§11.1).

## 7. Modes (D10)

| | audit | enforce |
|---|---|---|
| Gate webhook | **not configured**; CapacityOps observes Canary and Deployment objects and reports | `confirm-rollout` configured on the Canary |
| Fits | reported | Approved, reservation written |
| Insufficient / Unknown / Unsupported | reported (`CapacityAvailable=False`, Warning event) | Queued; gate returns non-2xx, so Flagger waits and retries |
| Incompatible revision mid-rollout | reported | blocked or aborted through Flagger's `rollback` hook; the primary is never touched (D11) |
| CapacityOps unavailable | **no effect on any rollout** | new rollouts held (fail closed); running production unaffected. Break-glass: remove the webhook from the Canary. |

Running production workloads never depend on CapacityOps: it is not in their data path or pod admission path. In audit mode it cannot block anything, because nothing calls it.

## 8. Security

- Dedicated ServiceAccount. Read-only `get/list/watch` on Deployments, ReplicaSets, Pods, ResourceQuotas, LimitRanges, HPAs, Namespaces and (optionally) `flagger.app` Canaries.
- Write only on `releaserequests`, `releaserequests/status`, `capacitypolicies/status`, `events`, and `leases` (leader election).
- No cluster-admin. No permission to modify workloads or quotas.
- Webhook served over a ClusterIP Service on a separate port. The chart ships a NetworkPolicy that allows ingress only from the Flagger namespace. It is never exposed outside the cluster.
- Non-root distroless image, read-only root filesystem, all capabilities dropped, seccomp `RuntimeDefault`, resource requests and limits, liveness and readiness probes.

## 9. Key decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Gate via Flagger `confirm-rollout`, not a mutating webhook on pods | Runs before Green scale-up; Flagger retries natively; no admission-path risk to production |
| D2 | Decisions only in the leader, per-namespace mutex, uncached reads. **Superseded for correctness by D12** (kept as a performance measure) | Simplest serialization; but leader election has no fencing |
| D3 | Reservation stored in RR status, outstanding = required − consumed | Survives restarts; no double counting as pods appear |
| D4 | Scoped quotas → Unsupported in v1alpha1. **Revised by D16** | Correctness over coverage; fail-closed in enforce |
| D5 | No pod watch; quota `status.used` + periodic requeue | Low memory on small clusters |
| D6 | Policy conflict → Unsupported. **Revised by D15** (one policy per namespace) | Avoids implicit precedence rules |
| D7 | Go toolchain pinned to 1.27.4 (`go 1.26.0` minimum); golangci-lint v2.15.0 | v2.13.1 cannot read Go 1.27 export data |
| D8 | Own revision hash, not Flagger's checksum. **Refined by D20** | The gate checksum identifies the previous revision (E1) |
| D9 | `S = N_p × P_new`; `N_g` = HPA `maxReplicas` when autoscaled. **Revised by D14:** `S` kept; `N_g` is Green's actual starting replica count | Measured peaks; refusals cause long backoff |

Decisions D10–D20 were approved by the project owner on 2026-12-13, after the [architecture review](reviews/architecture-review-2026-12.md). Where they change an earlier decision, the earlier row says so.

| # | Decision | Reason |
|---|---|---|
| D10 | **Audit mode needs no gate webhook.** In audit mode CapacityOps only observes and reports; the `confirm-rollout` webhook is configured only for enforcement. | E11: a configured but unreachable gate holds rollouts, which audit mode must never do (R4) |
| D11 | **Block or abort an incompatible new revision during an active rollout** (enforce mode), through the Flagger `rollback` hook, and never by touching the production (primary) workload. | E7: no second gate call for a mid-rollout revision; E14a: `rollback` aborts safely (R5) |
| D12 | **`CapacityPolicy.status` is the authoritative reservation ledger.** Every ledger change is a compare-and-swap on the policy's `resourceVersion`. A ReleaseRequest in `Approved` does not authorize anything unless the ledger holds a valid reservation for it. Leader election stays, but only as a performance measure. **Supersedes the correctness claim of D2.** | client-go leader election has no fencing; two deciders could double-book (review F-03) |
| D13 | **Keep exactly two CRDs for the MVP.** | Original brief; the ledger fits in `CapacityPolicy.status` (D12) |
| D14 | **Production HPA protection is a policy:** `NextScaleUp` (default), `MaxReplicas`, `FixedReplicas`, `Percentage`, or `None`. It follows each HPA's real `behavior`, replica limits and disabled scale-up. `NextScaleUp` protects one scale-up step, **not** growth to `maxReplicas` for the whole rollout. Green is sized at its actual starting replica count; promotion, rollback and cleanup demand are still computed. **Revises D9.** | `MaxReplicas` for both production and Green stacked two worst cases and would queue most releases (review F-08) |
| D15 | **A namespace is bound to exactly one CapacityPolicy in the MVP**, but the engine works on platform-neutral *constraint domains* that may span namespaces (OpenShift `ClusterResourceQuota` later). Overlapping constraints are evaluated independently, never summed. **Revises D6.** | OpenShift readiness without OpenShift dependencies |
| D16 | **Quota scopes the engine can model are evaluated** (`Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass`, `CrossNamespacePodAffinity`). Anything else is `Unsupported`, never ignored. **Revises D4.** | Scope matching is small and mirrors the apiserver's evaluator exactly |
| D17 | **Placeholder pods are not implemented.** They may be studied later in an isolated test phase. No pod create/delete permission is added for them. | Production-HPA, autoscaler, scheduler and cleanup risks (architecture §11.3) |
| D18 | **Calculation, logical reservation, admission validation and enforcement are separate layers.** Native admission policies (ValidatingAdmissionPolicy) are preferred where their guarantees suffice; they do not replace the transactional ledger. A validating admission webhook stays a future option. | Review §7.1; CEL cannot read quota usage or the ledger |
| D19 | **Kind-based integration tests run in GitHub Actions**, with explicit limits on resources, concurrency and run time, not on the shared development machine. | Local memory is shared with other projects (review F-19) |
| D20 | **Release identity is deterministic and computed by CapacityOps** from the canonical workload specification (pod template, strategy, replica field, tracked configuration), separate from a *demand digest* of the effective per-pod resources. The ReleaseRequest spec is immutable after creation, except `cancel` (false → true). **Refines D8.** | Approval must bind to exactly what will run (review F-04, F-05) |

## 10. Risks

| # | Risk | Evidence | Planned mitigation |
|---|---|---|---|
| R1 | **Stale approval**: quota availability changes between approval and scale-up | by design of point-in-time checks | re-evaluate on each gate call until `Deploying`; `approvalTTL`; `CapacityConflict` |
| R2 | **Premature reservation release** for failed or superseded releases | E10: Green runs on after `Failed`; E9: quota freed about 3s after `Failed` | release only when target replicas are 0 and no release pods exist |
| R3 | **Accounting race** between `ResourceQuota.status.used` and actual pods (admission charges synchronously, release lags deletion; the two cannot be read atomically) | terminating pods stay charged (E1) | list pods before reading quota; do not count terminating pods as consumed; any doubt counts twice, never zero times |
| R4 | **Audit mode when CapacityOps is down** | E11 | audit without a gate webhook (§7) |
| R5 | **Unapproved revision mid-rollout** | E7 | detect by template watch; abort via the `rollback` webhook in enforce mode (works: E14a) |
| R6 | **Manifest `replicas` bypass** | E8d | document the requirement; detect and report `CapacityConflict` |
| R7 | **Promotion cannot fit** after Green was approved (quota or demand changed) | E7, E10 | reserve `G + S` up front; re-check at `confirm-promotion` (holding works: E14b) |
| R8 | **Slow recovery after refused creates** (ReplicaSet backoff) | E3c, E10b | prevent refusals; do not assume freed quota is used immediately |
| R9 | **Onboarding needs 2×**: Flagger initialization runs the target and the new primary together | E1 timeline | document |
| R10 | **Unsynced quota limit** blocks decisions (`Unknown`) until the quota controller copies `spec.hard` to `status.hard` | envtest parity; admission source | normally seconds; reported with the limit's name |
| R11 | **Mutating admission webhooks** that change pod resources are invisible to the engine | by design | stated as an assumption in every result; Phase E may compare admitted pods with predictions |
| R12 | **Demand changes without a new revision** (LimitRange or RuntimeClass edits) | engine design | `DemandDigest`; re-evaluate on LimitRange changes (Phase C) |
| R13 | **Ledger size and write contention** on one `CapacityPolicy` object across many namespaces | D12 | bounded entries; measure in Phase C; per-namespace sharding is the fallback (needs owner approval) |
| R14 | **`NextScaleUp` protects one step only**; production may need more during a long rollout | D14 | document; offer `Percentage`/`MaxReplicas`; Phase D can re-check at `confirm-promotion` |
| R15 | **Pod-level resources, DRA claims and explicit overhead** are `Unsupported`, so enforce mode blocks such workloads | engine scope | report clearly; model when needed |
| R16 | **Green HPA growth during analysis** is not reserved | D14 | reported as an assumption; re-check at promotion |

## 11. Boundaries and future work

### 11.1 Four layers: calculation, reservation, admission, enforcement (D18)

| Layer | What it guarantees | Status |
|---|---|---|
| 1. **Capacity calculation** | a correct answer for a snapshot (§5) | implemented (Phase B) |
| 2. **Logical reservation** | CapacityOps-managed releases cannot be approved against the same capacity (ledger CAS, §6) | Phase C |
| 3. **Admission validation** | requests that bypass the gate can be refused or flagged at the API | Phase E |
| 4. **Actual enforcement** | the cluster refuses consumption of reserved capacity | partial: only Kubernetes quota admission enforces anything |

A logical reservation alone guarantees nothing against non-participants. Two rules follow:
- **Prefer native admission where its guarantees suffice.** A `ValidatingAdmissionPolicy` (CEL) can do a lot without CapacityOps in the request path: require the gate annotation on managed Deployments, forbid `spec.replicas` on Flagger targets (R6), refuse direct scaling of managed targets, and protect CapacityOps' own objects. It cannot read quota usage or the ledger, so it **cannot** replace the transactional reservation check.
- **A validating admission webhook remains an option** for checks that need the ledger, such as refusing a pod create that would eat reserved capacity. Its costs are latency, a failure mode on the pod path, and the risk of blocking production recovery (`failurePolicy`, namespace exclusions and break-glass are then mandatory). It is not chosen yet; Phase E decides with measurements.

### 11.2 OpenShift and shared quota (future)

No OpenShift dependency is added. The engine is ready for the following:

- **`ClusterResourceQuota`** becomes one constraint domain whose `Namespaces` is the set the quota selects. Its `status.total` gives hard and used, and `status.namespaces` gives per-namespace usage. **`AppliedClusterResourceQuota`** (the namespaced, read-only view) lets a namespace-scoped reader discover which cluster quotas apply. The domain model already evaluates any number of overlapping domains without summing them.
- **Shared quota across namespaces**: a domain covering several namespaces collects reservations and headroom from all of them (`Constraint.covers`). The ledger must then coordinate reservations across namespaces. With one policy per namespace (D15), two namespaces under different policies could share one cluster quota, so the ledger key must become the domain, not the policy. That is a Phase C design constraint: entries carry their domain IDs.
- **Platform capability discovery**: detect `quota.openshift.io` through API discovery, the same way Flagger CRDs are discovered, and report unknown quota kinds as `Unsupported`.
- **Security Context Constraints and arbitrary UIDs**: the image must run as any non-root UID with group 0 (no fixed `runAsUser` in the chart, writable paths group-owned), which works under `restricted-v2`.
- **Disconnected environments**: no runtime downloads; images and charts can be mirrored; nothing calls outside the cluster.

### 11.3 Placeholder pods: not implemented (D17)

A placeholder pod would hold quota for an approved release and be deleted just before the real pods are created. It is recorded here only for a possible isolated experiment. Risks:

1. **Release race**: between deleting placeholders and creating real pods, anything else can take the freed quota. Quota is not handed over atomically.
2. **Production HPA impact**: placeholders consume the quota production would scale into, unless they are sized and scoped carefully. That is the problem CapacityOps exists to prevent.
3. **Cluster Autoscaler**: pending placeholders trigger scale-up of real nodes (cost). Running placeholders keep nodes from scaling down.
4. **Scheduler**: placeholders occupy node capacity and may preempt or be preempted, depending on PriorityClass.
5. **Quota accounting delays**: usage is released only after the pod is gone (terminating pods stay charged, §5.6), so the real pods can be refused right after the placeholders are deleted.
6. **Operator failure** while placeholders exist leaves quota held with nobody to release it.
7. **Cleanup and orphans**: owner references and finalizers are needed, plus a sweeper for leftovers.
8. **OpenShift SCC**: placeholder pods need an SCC that admits them in every namespace.

The operator gets **no** pod create or delete permission for this.

### 11.4 Observability contract (future metrics)

Metrics are defined now and implemented in Phase F. Labels are bounded: namespace, policy, decision, reason code, resource, stage, mode. **Never** release names, revisions, identities or commit hashes.

| Metric | Type | Labels |
|---|---|---|
| `capacityops_evaluation_duration_seconds` | histogram | `mode` |
| `capacityops_decisions_total` | counter | `namespace`, `decision`, `reason`, `mode` |
| `capacityops_evaluation_errors_total` | counter | `reason` (`InvalidInput`, `QuotaStatusUnknown`, read errors) |
| `capacityops_available_capacity` | gauge | `namespace`, `domain`, `resource` |
| `capacityops_protected_headroom` | gauge | `namespace`, `resource`, `protection_mode` |
| `capacityops_reserved_capacity` | gauge | `namespace`, `resource` |
| `capacityops_releases` | gauge | `namespace`, `phase` |
| `capacityops_reservation_expirations_total` | counter | `namespace` |
| `capacityops_capacity_conflicts_total` | counter | `namespace` |
| `capacityops_gate_request_duration_seconds` | histogram | `code` |

`domain` is bounded by the number of quota objects. A per-release explanation goes in ReleaseRequest status, conditions and events, not in metrics. Dashboards and alert rules are examples only; nothing is installed.

### 11.5 Physical capacity and other future enhancements

None of these are implemented: node allocatable, Cluster Autoscaler maximum size, node-pool restrictions, affinity and anti-affinity, taints and tolerations, topology spread, zones, volume scheduling, pod IPs, cloud quotas, cost estimates, and prediction from history. If added, each answer must say which kind it is:

- **guaranteed**: what admission will enforce, which is namespace quota today;
- **estimated**: what the scheduler probably can place on existing nodes;
- **depends on provisioning**: what needs new nodes or cloud quota.

These kinds are never merged into one `Fits`.
