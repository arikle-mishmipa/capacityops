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
| `internal/reservation` | **Implemented (Phase C).** Ledger rules (pure: lookup, authorization, release safety, outstanding, queue order), binding resolution, snapshot loading with uncached reads, and the CAS store |
| `internal/controller` | **Implemented.** ReleaseRequest state machine, queue, expiry, revocation; CapacityPolicy status and ledger sweeper (Phase C). Flagger lifecycle, gate decisions and the storage preflight wiring (Phase D). |
| `internal/integrations/flagger` | **Implemented (Phase D).** HTTP gate for `confirm-rollout`, `confirm-promotion` and `rollback`; Canary read with discovery (absent CRD → not installed); deterministic ReleaseRequest creation |
| `internal/storage` | **Implemented (Phase D).** Pure storage preflight: volume identity, access-mode compatibility across rollout stages (§5.10) |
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
- **The `rollback` hook is reached only when Green is ready** (Phase D, Kind run 2; source `pkg/controller/scheduler.go` lines 354–378). Each interval Flagger first checks the target Deployment (`IsCanaryReady`) and returns early while it is still rolling out. A mid-rollout revision whose pods cannot all be created (quota) therefore never reaches the hook. Flagger fails it only when the Deployment reports `ProgressDeadlineExceeded`, after its own `spec.progressDeadlineSeconds` (default 600 s). The Canary's `progressDeadlineSeconds` applies only when the Deployment reports `MinimumReplicasUnavailable`. Until then the partial Green holds quota, with `FailedCreate` events. A mid-rollout revision whose Green does become ready (it fits, but is refused for another reason such as storage) reaches the hook and can be aborted.

**Failure to progress**

- While the primary is not fully updated, Flagger halts analysis. If a production HPA is blocked by quota within `maxUnavailable`, the primary stays "available", the halt never times out, and Green keeps the quota that production needs.

### 3.1 The gate as implemented (Phase D)

CapacityOps serves three Flagger webhooks on its own port (`--gate-bind-address`, default `:8090`; `0` disables), behind the ClusterIP Service `capacityops-gate`:

| Hook | URL | 200 when | Otherwise |
|---|---|---|---|
| `confirm-rollout` | `http://capacityops-gate.capacityops-system/gate/confirm-rollout` | the ledger authorizes the live revision (`reservation.Authorize`, fresh reads), or the namespace is in audit mode | 403 with the reason; Flagger stays `Waiting` and calls again every interval |
| `confirm-promotion` | `…/gate/confirm-promotion` | authorized **and** the promotion stage still fits when re-evaluated now (E14b) | 403 `PromotionHeld`; the reservation is kept; Flagger stays in `WaitingPromotion` |
| `rollback` | `…/gate/rollback` | enforce mode, the Canary is analysing, and the **running** revision is definitely not authorized (for example a mid-rollout revision refused for storage, D11). Flagger calls this hook only once Green is ready (D36) | 409 "no rollback"; Flagger continues |

Every call follows the same path:
1. Read the Canary through the uncached reader. A missing Flagger API returns 503; a missing Canary 404. Non-Deployment targets are `Unsupported` (403; 200 in audit mode).
2. Create or get the ReleaseRequest for the **live** target template. The gate never uses Flagger's `checksum` for identity (§3). The name is `<canary>-<10 hex of sha256(revision, target UID, primary UID)>`. Concurrent and repeated calls, from Flagger retries or several CapacityOps replicas, converge on one request through `AlreadyExists` (AT10). A request that ended without deploying the revision for good (`Completed`, `Superseded`, `Expired`, or `Failed` with `CanaryFailed`) is followed by `-r2`, `-r3`, … up to 10 attempts. `Cancelled` and `QueueTimeout` are kept and the gate keeps holding. A request with that name whose spec does not match the canary is refused (403), so a user cannot pre-create a request that the gate would trust.
3. Run the controller's own decision (the same code as a reconcile, including ledger writes), then answer from the ledger.

Errors return 503, which Flagger treats as a refusal for the gates and as "no rollback" for `rollback`. The server runs on every replica: correctness comes from the ledger CAS, not from leadership. It limits bodies to 64 KiB, each call to 8 s, and in-flight calls to `--gate-max-in-flight` (default 8), answering 503 when busy. It is plain HTTP inside the cluster. The NetworkPolicy that admits only Flagger is Phase E (R23).

**Failure direction.** If CapacityOps is down, `confirm-rollout` and `confirm-promotion` fail closed (Flagger waits), and `rollback` fails open (no abort): a down CapacityOps can never abort a rollout (R24).

## 4. Release lifecycle *(direct requests: Phase C; Flagger: Phase D)*

```mermaid
stateDiagram-v2
  [*] --> Requested
  Requested --> Approved: fits, ledger entry written (enforce) / reported (audit)
  Requested --> Queued: insufficient | Unknown | Unsupported | behind the queue head | concurrency limit | ledger full
  Queued --> Approved: head of the namespace queue and fits (re-evaluated on watch events)
  Queued --> Failed: queueTimeout
  Approved --> Deploying: pods of the approved revision observed (entry claimed)
  Approved --> Expired: approvalTTL elapsed with no pod of the revision
  Approved --> Queued: revalidation no longer fits (revoked) | entry lost | binding changed
  Deploying --> Completed: rollout finished (direct-request rule, below)
  Deploying --> Queued: entry lost and nothing running (re-admission, fail closed)
  Requested --> Superseded: target now runs another revision
  Queued --> Superseded
  Approved --> Superseded
  Deploying --> Superseded
  Requested --> Cancelled: spec.cancel
  Queued --> Cancelled
  Approved --> Cancelled
  Deploying --> Cancelled
  Deploying --> Failed: target deleted or replaced | Canary Failed (CanaryFailed) | Canary deleted (CanaryNotFound)
  Deploying --> Completed: Canary Succeeded after the entry was created (CanarySucceeded)
  Completed --> [*]
  Failed --> [*]
  Expired --> [*]
  Cancelled --> [*]
  Superseded --> [*]
```

The legal transitions are a table in code (`legalTransitions`, `internal/controller/releaserequest_status.go`) and are unit tested:
- Terminal phases never change.
- `Requested`, `Queued` and `Approved` may reach any phase. A crash between the ledger write and the status write can skip a phase, and the ledger, not the status, says what is true.
- `Deploying` never returns to `Requested` or `Expired`: a claimed reservation never lapses by time.

**Phase versus authorization.** The phase is a report. Only the ledger authorizes (§6.5). An `Approved` status without a matching ledger entry authorizes nothing, and the next reconcile re-evaluates it (test C11).

**When a reservation is released.** A terminal phase does not free capacity by itself. The entry is removed at once only if the release never started (no pod of its revision exists). Otherwise it becomes `Releasing` and stays counted until the rollout's pods are gone (§6.2).

**Completion of a direct request (Phase C rule, D27).** Without Flagger, CapacityOps sees only Deployments and their pods:
- `RollingUpdate`: complete when the target runs the approved revision, is quiescent (observed generation current, all replicas updated and available, no surplus pods) and all its pods carry the revision.
- `BlueGreen`: complete when Green is back to 0 with no pods and the baseline is quiescent.

A promotion and a rollback both end in that state, so this rule cannot tell success from rollback for BlueGreen.

**Flagger-managed requests (Phase D).** Requests created by the gate carry an owner reference to the Canary and the labels `app.kubernetes.io/managed-by: capacityops` and `capacityops.io/source: flagger`. For them the Canary status decides:
- **Claim** when Flagger starts the rollout (`Progressing`, `WaitingPromotion`, `Promoting`, `Finalising`) or when pods of the revision exist, whichever comes first.
- **Completed** (`CanarySucceeded`) when the Canary is `Succeeded` and the target is quiescent. **Failed** (`CanaryFailed`) when it is `Failed` or terminating. A terminal Canary phase counts only if its `lastTransitionTime` is after the entry was created, so the previous rollout's `Succeeded` is never mistaken for this one's.
- In both cases the entry becomes `Releasing` and is removed only through `ReleaseSafe`, after Green is back to 0 and its pods are gone (E10). During `Promoting` and `Finalising` the request is re-checked every 5 s.
- **Promoted primary pods are attributed** (ends R18). Flagger sets a fresh random `flagger-id` annotation on every promotion, so each promotion creates a new primary ReplicaSet. Pods of the approved revision in primary ReplicaSets created at or after the claim are counted as consumed by the promotion reservation (`attributablePromotedPods`), up to the planned number.
- **A new revision right after a promotion** does not make the promoted request `Superseded`. When CapacityOps sees the Canary `Promoting` or `Finalising` while the request's revision is live, it sets the `Promoted` condition; a later revision then ends the request as `Completed` (or `Failed` if Flagger failed the promotion). Found on Kind, where a release pushed seconds after `Succeeded` otherwise relabelled the promoted one (AT12b).
- **Canary deleted**: the request fails with `CanaryNotFound`. **Flagger API missing**: the request waits with `FlaggerNotInstalled`; nothing is approved.

**Conditions and reasons.** Each request carries `Approved`, `Reserved`, `CapacityAvailable`, `CapacityConflict` and, since Phase D, `StorageSafe` and `Promoted` conditions. Phase D adds the reason codes `CanarySucceeded`, `CanaryFailed`, `CanaryNotFound`, `FlaggerNotInstalled`, `PromotionHeld`, `StorageConflict`, `RevisionNotAuthorized`, `PromotionObserved` and the storage codes of §5.10. Each phase change has a machine-readable `reasonCode`, for example `Reserved`, `QueuedBehind`, `ConcurrencyLimit`, `LedgerFull`, `InsufficientQuota`, `ApprovalRevoked`, `RolloutStarted`, `RolloutQuiescent`, `ApprovalExpired`, `QueueTimeout`, `Superseded`, `Cancelled`, `PolicyConflict`, `NoPolicy`, `BindingChanged` or `ReservationLost`. `status.queuePosition` shows the position in the namespace queue.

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

### 5.10 Storage preflight *(Phase D: `internal/storage`, read-only)*

A separate, pure check next to the capacity engine. It answers one question: **could the release's pods share persistent storage with other pods in a way the volume's access mode does not allow?** It reserves nothing and enforces nothing at admission.

**Inputs** (`reservation.LoadStorage`, uncached reads): the namespace's PVCs, all PVs and StorageClasses, and every pod in the namespace (running and terminating, any owner, StatefulSets included). Volumes come from containers, init containers and sidecars, through both `volumeMounts` and `volumeDevices`.

**Identity: what "the same storage" means.** Claims are never compared by name alone.
- A bound claim resolves to its PV. The identity is the PV's backing source: CSI driver plus `volumeHandle` (hashed, `csi/<driver>/<16 hex>`, so handles never appear in status), NFS server and path, hostPath, local path, or the in-tree GCE PD, AWS EBS and Azure Disk IDs. Two different claims that resolve to the same backing volume are the same storage (S06).
- A claim still pending with a dynamically provisioning class gets a claim identity (`claim/<uid>`), since a fresh volume will be provisioned for it.
- A pending claim with a `no-provisioner` class or no class, a PV with another source, or a missing claim or PV gives **Unknown identity** (S09).
- Claims bound to the same PV from other namespaces are read too (at most 8 such namespaces; more is an error, fail closed).

**Stages.** The users of each identity are counted per rollout stage:
- *Candidate*: the release's new pods (Green at its starting size) plus every other pod that mounts the identity.
- *Promotion*: in addition, the new primary pods (BlueGreen) or the rolling surge (RollingUpdate).

Read-only access is decided per pod, over containers, init containers (sidecars included) and ephemeral containers: a volume is read-only if every mount of it is `readOnly`, or if the claim volume itself is `readOnly`. A raw block device (`volumeDevices`) counts as writable. A claim that is declared but not mounted counts as writable (fail closed).

**Rules** (identity with more than one user in a stage):

| Access modes | Writers | Result |
|---|---|---|
| `ReadWriteOncePod` | any | `ExclusiveVolumeConflict` (S03) |
| `ReadWriteMany` or `ReadOnlyMany` | at least one | `SharedWritableVolume` (S04): blocked by default; no compatibility policy exists yet |
| `ReadWriteOnce` | at least one | `SharedWritableVolume` (S02, S08) |
| `ReadWriteOnce` | none | `PotentialMultiAttachConflict` (S14): RWO cannot be attached to two nodes even read-only |
| `ReadOnlyMany`/`ReadWriteMany` | none | safe (S07) |
| none recorded | — | `StorageCompatibilityUnknown` |

Other cases: an inline non-local volume source in the release (for example inline CSI or NFS) gives `UnsupportedStorageConfiguration`. Ephemeral volumes (`emptyDir`, generic ephemeral claims, ConfigMaps, Secrets, projected) are per pod and safe. Stateless workloads give `NotApplicable` (S01). Terminating pods still count as users (S11).

**Decision.** `Safe`/`NotApplicable` pass; `Conflict` → decision `Unsafe`; `Unknown` → `Unknown`; `Unsupported` → `Unsupported`. Capacity is checked first, then storage; both must pass (S13). In enforce mode anything but a pass queues the release and the gate refuses. In audit mode the result is reported as a `StorageRisk` Warning event and the `StorageSafe` condition, and nothing is blocked (S12).

**Binding.** The result is stored in `status.storage` (decision, reason, digest, up to 16 volumes and 16 issues with the users involved) and in the ledger entry's evidence (`storageDecision`, `storageDigest`). The digest covers the storage facts (claims, identities, access and volume modes, read-only flags), so a change to any of them changes the digest. The check runs on every reconcile and gate call, and PVC changes trigger a reconcile. If an unclaimed approval stops passing, it is revoked like a capacity change (S10). **An active reservation is never released because a new storage check fails**: the conflict is reported (`CapacityConflict` event) and, in enforce mode, the promotion is held.

**Consequence for BlueGreen.** Green and the new primary pods run together during promotion. Any claim that is shared and writable is therefore a conflict at promotion by construction. Such workloads cannot be released by BlueGreen through CapacityOps in enforce mode; that is the intended, conservative result (R27).

**Limits.** This is API-level validation. It says what the Kubernetes objects allow, not what the storage driver will do (a single-node Kind cluster, for example, lets two pods mount one RWO volume). It knows nothing about database schemas, application locking, file formats, corruption by application logic, replication or quorum, migrations, or rollback data compatibility, and separate volumes do not guarantee that the data is compatible. It covers managed release paths only: unmanaged pods can still mount any claim. StatefulSet pods are recognized as users of storage, but StatefulSet rollouts are not supported (§11.6).

## 6. Reservations and concurrency *(implemented in Phase C: `internal/reservation`, `internal/controller`)*

> **A logical reservation holds no Kubernetes quota.** A ledger entry stops other *CapacityOps-managed* releases from being approved against the same capacity, and nothing else. Unmanaged pods, manual scaling, HPAs and other controllers can still consume that capacity, and the API server will admit them. CapacityOps detects this afterwards (`CapacityConflict`, revocation of unclaimed approvals) but cannot prevent it. §11.1 separates the four layers.

### 6.1 Ledger (D12)

The ledger is `CapacityPolicy.status.reservations`: a list keyed by `id`, sorted, at most `MaxLedgerEntries` = 256 entries (enforced by the CRD schema; test C23). Each entry records:

| Field | Meaning |
|---|---|
| `id` | `rr-<ReleaseRequest UID>`: one entry per request, so repeated reconciles cannot duplicate it |
| `request` | owner: namespace, name, **UID** (a recreated request with the same name is a different owner) |
| `policyUID`, `policyGeneration` | the policy and the spec generation it was decided under |
| `target`, `baseline` | workload names and UIDs |
| `strategy`, `identity` | `BlueGreen`/`RollingUpdate`; revision and demand digest (D20) |
| `domains` | IDs of the quota domains it was evaluated against (not namespace names) |
| `podScope`, `podCharge` | scope attributes and per-pod quota charge of the new template |
| `peak` | peak additional demand over the reserved stages (§5.2) |
| `attributablePods` | how many existing pods of the revision may offset the peak (D25) |
| `outstanding` | what other evaluations count: `peak` minus the part already in quota usage |
| `state` | `Reserved`, `Active` or `Releasing` (§6.2) |
| `createdAt`, `expiresAt`, `claimedAt`, `releasingSince`, `releaseReason` | lifecycle times |
| `evidence` | decision, reason code, limiting domain and resource, remaining amount, evaluation time |

A full ledger of 256 entries measured **577,549 bytes** as JSON in envtest, about 2.2 KiB per entry and 37% of etcd's default 1.5 MiB object limit (C23). When the ledger is full, a new request is queued with `LedgerFull`; it is never approved without an entry. Every write rewrites the whole status, so cost grows with ledger size (R13).

### 6.2 Entry states

```mermaid
stateDiagram-v2
  [*] --> Reserved: admission (CAS)
  Reserved --> Active: pods of the revision observed (claimed)
  Reserved --> [*]: expired / cancelled / revoked / superseded, no pod exists
  Active --> Releasing: request terminal or deleted, or policy deleted, pods remain
  Reserved --> Releasing: request deleted or policy deleted, pods may exist
  Releasing --> [*]: ReleaseSafe
  Active --> [*]: rollout finished and ReleaseSafe
```

- **Reserved** (unclaimed): approved, no pod of the revision yet. It expires at `expiresAt` = approval + `approvalTTL`. A policy change or new usage that makes it no longer fit revokes it (C13, C14).
- **Active** (claimed): pods of the approved revision exist. It never expires by time and is never revoked by capacity changes, because revoking would free nothing: the pods exist. Conflicts are reported instead (§6.8).
- **Releasing**: the request ended, or the request or policy was deleted, while pods of the release may remain. It keeps counting in full until `ReleaseSafe` holds.

`ReleaseSafe` holds in three cases: the entry was never claimed and no pod of its revision exists; the rollout finished (§4); or the target is gone and no pod of any of its ReplicaSets remains. Only then is the entry removed (R2).

### 6.3 Write protocol

1. **Fresh reads.** Each decision reads the request, the namespace, all policies (one LIST) and the workload snapshot from the API server through the manager's uncached `APIReader`. Pods are listed before quotas (R3). The informer cache only triggers reconciles; it never feeds a decision.
2. **Decide** with the pure engine, counting the `outstanding` of every entry in every policy except the request's own.
3. **Compare-and-swap.** `Status().Update` carries the `resourceVersion` that was read. There is no unconditional patch anywhere on the ledger.
4. **On conflict (409)** the whole attempt is discarded. `reservation.Retry` waits a jittered backoff (6 attempts, 10 ms doubling, at most 500 ms each) and runs the attempt again from step 1. A computed approval is never replayed; it is recomputed from the new state. If the attempts run out, the request is requeued after 2 s.
5. **Status after ledger.** The request status is written only after the ledger write succeeded, also with its `resourceVersion`.

Before writing a policy's first entry, the store adds the finalizer `capacity.capacityops.io/ledger` to the policy and restarts the attempt. A deleted policy therefore keeps its ledger until every entry is released (C13b).

Leader election stays on, but only to avoid duplicate work. Correctness does not depend on it: a second replica loses the compare-and-swap (T25 runs two managers without leader election).

### 6.4 One policy per namespace (D21)

Entries of one namespace must all be in the same ledger. Otherwise two deciders could compare-and-swap two different policy objects and double-book. A CAS on one object is **not** a transaction across several objects. The protocol:

1. **Binding.** A namespace is governed only if exactly one live policy selects it. With two or more, the binding is `PolicyConflict`: no reservation is made, enforce-mode requests wait, and the policy reports `NamespaceConflict=True` with the namespaces (C19). With none, the request reports `NoPolicy`. An invalid selector fails closed.
2. **Global counting.** Each decision counts the entries of *all* policies in that namespace, read in one LIST, which is a consistent snapshot. The namespace is read before the policy LIST.
3. **Validate after write.** After the entry is written, the store re-reads the namespace and the policies. If the namespace is no longer governed by exactly the policy just written, it withdraws the entry and the request is re-evaluated (`ErrBindingChanged`).

**Why this is safe.** Take two deciders that book entries for the same namespace into different policies P and Q. Each wrote its entry and then re-read the binding. If either re-read saw the other binding, it withdrew its entry. If both re-reads saw their own binding, then the binding changed from P to Q, or back, between the two writes. The later writer read the binding after that change. Its single LIST of all policies came after its namespace read, so it already contained the earlier entry, and the later decision counted it. This relies on API server reads being linearizable, which holds for uncached reads served from etcd quorum.

The CRD schema cannot express "selectors do not overlap", so overlap is not rejected at creation. It is detected and fails closed. A validating admission policy could reject overlapping selectors in the future (Phase E).

### 6.5 Authorization

`reservation.Authorize` is the only authorization rule, and every gate (Phase D) must call it on fresh reads. All of these must hold:
1. exactly one policy governs the namespace;
2. that policy holds an entry for the request's **UID**;
3. the entry's `policyUID` and `policyGeneration` match the live policy, so a spec change re-decides before anything is authorized;
4. the entry's revision equals the live target revision, so a stale approval cannot pass to a newer revision;
5. the entry is `Active`, or `Reserved` and not yet expired.

Request status never takes part. Tests C11, C12 and C25 forge or lose status and check that nothing is authorized.

### 6.6 Accounting (no double counting)

| Quantity | Source | Counted where |
|---|---|---|
| Actual quota usage | `ResourceQuota.status.used` | in every evaluation, from the API |
| Outstanding reservations | ledger entries of *other* requests | added to usage, per domain and namespace |
| Protected production headroom | computed live from the HPAs of other workloads (§5.3), once per workload | added once per evaluation; **never stored in entries**, so two competing releases do not each add the same headroom |
| Additional rollout demand | the engine's stages; their peak becomes the entry's `peak` | in the request's own evaluation, and in others' as `outstanding` |

**Reserved to consumed.** `outstanding = max(0, peak − min(consumedPods, attributablePods) × podCharge)`, per resource. `consumedPods` counts the release's own non-terminating pods of the approved template. They are already in `status.used`, so the reservation shrinks by exactly what usage grows. Terminating pods stay in usage and are not consumed: they count twice, which is safe, never zero times (§5.6).

**Worked example** (BlueGreen, measured in envtest, test C21). Production runs 2 × 250m = 500m, quota `requests.cpu` is 2, Green starts at 2 replicas and promotion adds 2: peak 1000m, `attributablePods` = 2.

| Step | `status.used` | Entry `outstanding` | used + outstanding | Left for other releases |
|---|---|---|---|---|
| before | 500m | none | 500m | 1500m |
| approved (`Reserved`) | 500m | 1000m | 1500m | 500m |
| 1 Green pod running (`Active`) | 750m | 750m | 1500m | 500m |
| 2 Green pods | 1000m | 500m | 1500m | 500m |
| promotion: 2 new primary pods | 1500m | 500m | 2000m | 0 (Phase C: promoted pods are not yet attributed, so they count twice) |
| Green to 0, old primary gone, rollout finished | 500m | removed | 500m | 1500m |

In Phase C, `attributablePods` for BlueGreen covers Green's planned pods only. Promoted primary pods cannot be told apart from the old primary's pods without Flagger's status, so they are counted both in usage and in the reservation. This is conservative: capacity is over-counted during promotion, never under-counted. Phase D attributes them.

**Unplanned growth (C24, D25).** If Green's own HPA grows it beyond its planned replica count, the extra pods offset nothing: the promotion demand stays outstanding. The request reports `CandidateBeyondPlan` and raises `CapacityConflict` when the rest no longer fits.

**Transitions implemented, simulated or deferred** (envtest has no controller-manager or scheduler; tests create ReplicaSets and pods and write Deployment and quota status themselves):

| Transition | Phase C |
|---|---|
| admission, queueing, revocation, expiry, cancellation, supersede, sweep, policy deletion | implemented, tested against a real API server |
| claim when pods appear; outstanding shrinking as pods are charged | implemented; pods created by tests and charged by the real quota admission plugin |
| quota release after pod deletion | simulated: tests subtract usage, because envtest has no quota controller |
| Deployment rollout progress and completion | simulated: tests write Deployment status |
| Flagger phases (Progressing, Promoting, Finalising, Succeeded, Failed), attribution of promoted pods, success versus rollback | deferred to Phase D |

### 6.7 Queue and fairness

- **Order.** Strict FIFO per namespace by `(creationTimestamp, name, UID)`. The UID breaks ties deterministically. Only waiting requests take part: not terminal, not cancelled, holding no entry in any policy.
- **No backfill.** Only the head of a namespace queue is evaluated for admission. A small request that would fit never overtakes a blocked head, so a large release cannot starve (C20). The cost is head-of-line blocking, bounded by the head's `queueTimeout` (default 1h, then `Failed`) or its cancellation (C20b). Queues of different namespaces are independent.
- **Concurrency.** `maxConcurrentRollouts` (default 1) counts `Reserved` and `Active` entries of the namespace across all policies.
- **Re-evaluation.** Watches enqueue the affected requests when any of these change: ResourceQuota, LimitRange, HPA, a Deployment that is a target or baseline, the Namespace, any CapacityPolicy, or a request that leaves the queue or releases an entry (its queue neighbours). There is no pod watch (D5). Periodic resyncs are bounded: 30 s while `Approved` or `Deploying`, 60 s while `Queued`, 15 s while an entry is `Releasing`. Conflicts retry with bounded backoff, so there is no busy loop. The watch-driven path is tested with a real manager (C10/C07 watch test).

### 6.8 Capacity changes after approval

| Change | Phase C behaviour | Later |
|---|---|---|
| quota hard limit lowered, or usage grows (unmanaged pods, manual scaling, production HPA growth) | the next reconcile re-evaluates. An unclaimed entry that no longer fits is **revoked** (`ApprovalRevoked`, back to `Queued`). An active one is kept and flagged `CapacityConflict=True` with a Warning event (C13, C14) | Phase D re-checks at `confirm-promotion`; Phase E may refuse the consumption itself |
| policy spec changed | entries of the old generation authorize nothing until revalidated under the new one (C13) | |
| policy switched to audit | unclaimed entries withdrawn; active ones kept until released (C13) | |
| policy deleted | entries become `Releasing`, the finalizer holds the ledger until they are released (C13b) | |
| capacity inputs unavailable or inconsistent (unsynced limit, unsupported quota, missing target) | `Unknown`/`Unsupported`; never approved in enforce mode (C16) | |
| Green HPA growth beyond the plan | `CandidateBeyondPlan`, `CapacityConflict` when it no longer fits (C24) | Phase D: optional Green-growth reservation |
| mutating admission changes pod resources | not detectable (R11) | Phase E: compare admitted pods with predictions |

Revalidation narrows the window between check and use. It does not remove it: between two reconciles any participant can consume capacity (§6.10).

### 6.9 Crash recovery

No state is kept in memory. Every reconcile re-derives everything from the API.

| Failure point | State after restart | Recovery | Test |
|---|---|---|---|
| ledger written, request status not | entry present, status stale | the next reconcile finds the entry and completes the status | C05 |
| status update fails after a successful ledger write | same as above | same | C05 |
| crash during cancellation | `cancel` set, entry present | the next reconcile cancels and removes the unclaimed entry | C07 |
| crash during expiry | entry expired, still present | the next reconcile expires and removes it | C08 |
| restart with several active reservations | entries present | nothing is rewritten; authorization re-derived | C06 |
| request deleted while an entry exists | orphan entry | sweeper: removed if safe, otherwise `Releasing` until the pods are gone | sweeper test |
| request recreated with the same name, different UID | old entry orphaned | new request gets its own entry; sweeper releases the old one | C12 |
| two replicas reconcile the same request | concurrent CAS | one write wins; the other recomputes and finds the entry | C03, T25 |
| two replicas reconcile different requests on one ledger | concurrent CAS | each loser recomputes with the winner's entry counted | C01, C02, T25 |
| policy deleted or modified with entries | as in §6.8 | | C13, C13b |
| stuck ledger finalizer (operator gone for good) | policy cannot be deleted | an administrator removes the finalizer: `kubectl patch capacitypolicy NAME --type=json -p '[{"op":"remove","path":"/metadata/finalizers"}]'`. The logical reservations are lost; running pods are unaffected | documented |

Request objects carry no finalizer. A deleted request's entry is handled by the policy sweeper, so deleting a request never hangs and garbage collection, which envtest does not run, is not needed.

### 6.10 Guarantees and remaining race windows

**Guaranteed** within the supported model (namespaced ResourceQuotas, one policy per namespace, all participants going through CapacityOps):
- no two managed releases are approved against the same capacity;
- no approval without a ledger entry;
- no duplicate entries;
- no entry lost silently;
- no entry released while pods of its release may remain;
- recovery after a crash at any step.

**Not guaranteed. Remaining windows:**
1. **Non-participants** (unmanaged pods, manual scaling, HPAs, other controllers) can consume reserved capacity at any time. This is detected afterwards, never prevented.
2. **Check versus use.** Between an approval and the first pod, quota can change. The gate (Phase D) re-checks, but a window remains between the gate's answer and pod creation.
3. **Quota release lag and force deletion (R3).** Usage is released by the quota controller after deletion, so a deleted pod counts twice for a while (safe). Force-deleted pods whose containers still run are not visible at all.
4. **Direct requests are advisory.** Without a gate, nothing stops a Deployment from rolling out before approval, after expiry or after cancellation. CapacityOps then reports; it does not control the Deployment.
5. **Clock skew between replicas** shifts expiry of unclaimed entries by the skew.
6. **Mutating admission** (R11).
7. **Shared quota across namespaces** governed by different policies (OpenShift `ClusterResourceQuota`) is outside the supported model. A CAS on one policy does not coordinate with another policy, so such configurations must not be presented as fully protected (§11.2).

The race detector and repeated runs found no data race or double booking in the tests. That shows the absence of in-process data races in those runs. It does not prove distributed correctness, which rests on the protocol above and the API server's compare-and-swap.

### 6.11 Expiry and the Flagger lifecycle contract (implemented in Phase D)

- **Unclaimed entries expire.** Expiry is evaluated against an injectable clock (tests use a fake clock and no long sleeps).
- **Claimed entries never expire by time** (C09). They end only through `ReleaseSafe`.

The Flagger integration (Phase D) must:
- call `Authorize` on fresh reads for every `confirm-rollout` and `confirm-promotion` call, and answer 200 only when it allows;
- claim the entry when Flagger starts the rollout, not only when pods are seen;
- map Canary `Succeeded`, `Failed` and rollback to request phases, and attribute promoted primary pods so that they stop counting twice;
- release only through `ReleaseSafe`, after Green is back to 0 and its pods are gone, even after `Failed` (E10);
- re-check the promotion stage at `confirm-promotion` and hold the promotion if it no longer fits (E14b).

No renewal call is needed: an `Active` entry has no TTL. Phase D implements each item: the gate (§3.1), the claim and Canary mapping and promoted-pod attribution (§4), `ReleaseSafe` after `Failed` (envtest AT13 and the Kind failed-rollout scenario), and the promotion re-check (E14b).

## 7. Modes (D10)

| | audit | enforce |
|---|---|---|
| Gate webhook | **not needed**; if it is configured anyway it always answers 200 (and `rollback` never aborts) | `confirm-rollout`, `confirm-promotion` and `rollback` configured on the Canary (§3.1) |
| Fits | reported | Approved, reservation written |
| Insufficient / Unknown / Unsupported | reported (`CapacityAvailable=False`, Warning event) | Queued; gate returns non-2xx, so Flagger waits and retries |
| Incompatible revision mid-rollout | reported; never locked | **refused at admission** while the release is reserved (revision lock, D37); the `rollback` hook remains a second line for revisions admitted under break-glass (D36). The primary is never touched |
| Storage conflict or unknown storage (§5.10) | `StorageRisk` event and `StorageSafe=False` | queued; gate refuses |
| Promotion no longer fits | reported | `confirm-promotion` refused; reservation kept |
| CapacityOps unavailable | **no effect on any rollout** | new rollouts held (fail closed); reserved revisions stay locked; running production, scaling and recovery unaffected. Break-glass: an authorized grant (D40) |

Running production workloads never depend on CapacityOps: it is not in their data path or pod admission path. In audit mode it cannot block anything, because nothing calls it.

## 8. Security

**Operator RBAC** (generated `config/rbac/role.yaml`; verified against a real API server in test C25, using that role only):

| Resource | Verbs | Why |
|---|---|---|
| pods, resourcequotas, limitranges, namespaces, deployments, replicasets, horizontalpodautoscalers, runtimeclasses | get, list, watch | snapshot inputs; read-only |
| persistentvolumeclaims, persistentvolumes, storageclasses | get, list, watch | storage preflight (§5.10); read-only |
| flagger.app canaries | get | Canary status (Phase D); read-only, no watch |
| releaserequests | get, list, watch, **create** | the Flagger gate creates the request for a canary's live revision (Phase D). The operator never edits or deletes request specs |
| releaserequests/status | get, update | report decisions |
| capacitypolicies | get, list, watch, **update** | update is needed only to add and remove the ledger finalizer |
| capacitypolicies/status | get, update | the ledger (compare-and-swap) and policy status |
| capacitypolicies/finalizers | update | ledger finalizer |
| events.k8s.io events | create, patch | Kubernetes Events |
| coordination.k8s.io leases | leader election (separate role) | |

No create, delete, update, patch or scale on pods, Deployments, ReplicaSets, StatefulSets, HPAs or quotas. No write on PVCs, PVs, StorageClasses or VolumeAttachments. C25 checks that each of these is refused for the operator, including the `scale` subresource and StatefulSet pods. No cluster-admin.

**Authorization boundary for direct requests.**
- Creating a ReleaseRequest needs `create` on `releaserequests` in that namespace (the `releaserequest-editor-role`). It grants nothing else: no access to other namespaces, Deployments or status.
- A request can only target workloads in its own namespace.
- A user who can submit a request cannot write its status or the ledger, because the editor roles grant only `get` on status subresources (C25). Forged status would not authorize anything anyway (§6.5).
- A policy editor can change policy specs, but not `status`, so not the ledger. Policy specs are cluster-wide and should be granted only to platform administrators. A policy editor can also remove the ledger finalizer, which drops logical reservations; treat that role as administrative.

**Other measures.**
- The gate is served on a separate port behind a ClusterIP Service. It is never exposed outside the cluster. Phase E: every call is verified against live pod state (source IP, namespace, selector, ServiceAccount; D39) and the chart's NetworkPolicy admits only the Flagger pods (enforcement proven with traffic on Kind, E15). TLS is not configured (phase-e.md §5).
- Phase E admission policies: revision lock (D37), status integrity, break-glass authorization (D40), gate wiring on enforced Canaries (D43). Threat model: phase-e.md §5.
- A gate caller can only make CapacityOps evaluate a canary that exists. It cannot choose the revision (the live template decides), approve anything the ledger would not, or make the rollback hook abort a revision that is authorized.
- Non-root distroless image, read-only root filesystem, all capabilities dropped, seccomp `RuntimeDefault`, resource requests and limits, liveness and readiness probes.

## 9. Key decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Gate via Flagger `confirm-rollout`, not a mutating webhook on pods | Runs before Green scale-up; Flagger retries natively; no admission-path risk to production |
| D2 | Decisions only in the leader, per-namespace mutex, uncached reads. **Superseded for correctness by D12** (kept as a performance measure) | Simplest serialization; but leader election has no fencing |
| D3 | Reservation stored in RR status, outstanding = required − consumed. **Superseded by D12** (the ledger is in `CapacityPolicy.status`; RR status only mirrors it); the outstanding rule is kept and refined by D25 | Survives restarts; no double counting as pods appear |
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
| D11 | **Block or abort an incompatible new revision during an active rollout** (enforce mode), through the Flagger `rollback` hook, and never by touching the production (primary) workload. **Narrowed by D36** after Phase D measurements. | E7: no second gate call for a mid-rollout revision; E14a: `rollback` aborts safely (R5) |
| D12 | **`CapacityPolicy.status` is the authoritative reservation ledger.** Every ledger change is a compare-and-swap on the policy's `resourceVersion`. A ReleaseRequest in `Approved` does not authorize anything unless the ledger holds a valid reservation for it. Leader election stays, but only as a performance measure. **Supersedes the correctness claim of D2.** | client-go leader election has no fencing; two deciders could double-book (review F-03) |
| D13 | **Keep exactly two CRDs for the MVP.** | Original brief; the ledger fits in `CapacityPolicy.status` (D12) |
| D14 | **Production HPA protection is a policy:** `NextScaleUp` (default), `MaxReplicas`, `FixedReplicas`, `Percentage`, or `None`. It follows each HPA's real `behavior`, replica limits and disabled scale-up. `NextScaleUp` protects one scale-up step, **not** growth to `maxReplicas` for the whole rollout. Green is sized at its actual starting replica count; promotion, rollback and cleanup demand are still computed. **Revises D9.** | `MaxReplicas` for both production and Green stacked two worst cases and would queue most releases (review F-08) |
| D15 | **A namespace is bound to exactly one CapacityPolicy in the MVP**, but the engine works on platform-neutral *constraint domains* that may span namespaces (OpenShift `ClusterResourceQuota` later). Overlapping constraints are evaluated independently, never summed. **Revises D6.** | OpenShift readiness without OpenShift dependencies |
| D16 | **Quota scopes the engine can model are evaluated** (`Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass`, `CrossNamespacePodAffinity`). Anything else is `Unsupported`, never ignored. **Revises D4.** | Scope matching is small and mirrors the apiserver's evaluator exactly |
| D17 | **Placeholder pods are not implemented.** They may be studied later in an isolated test phase. No pod create/delete permission is added for them. | Production-HPA, autoscaler, scheduler and cleanup risks (architecture §11.3) |
| D18 | **Calculation, logical reservation, admission validation and enforcement are separate layers.** Native admission policies (ValidatingAdmissionPolicy) are preferred where their guarantees suffice; they do not replace the transactional ledger. A validating admission webhook stays a future option. | Review §7.1; CEL cannot read quota usage or the ledger |
| D19 | **Kind-based integration tests run in GitHub Actions**, with explicit limits on resources, concurrency and run time, not on the shared development machine. | Local memory is shared with other projects (review F-19) |
| D20 | **Release identity is deterministic and computed by CapacityOps** from the canonical workload specification (pod template, strategy, replica field, tracked configuration), separate from a *demand digest* of the effective per-pod resources. The ReleaseRequest spec is immutable after creation, except `cancel` (false → true). **Refines D8.** | Approval must bind to exactly what will run (review F-04, F-05) |

Decisions D21–D28 were made in Phase C (2026-12-13), within the approved Phase C scope.

| # | Decision | Reason |
|---|---|---|
| D21 | **One policy per namespace is enforced by protocol, not by the schema.** Overlap leads to `PolicyConflict` and no reservation (fail closed). Every decision counts entries from all policies in one LIST, and each write is validated afterwards against the binding (§6.4). | A CAS on one object is not atomic across policies; a list check alone is only eventually consistent |
| D22 | **Entry states `Reserved` → `Active` → `Releasing`.** Only unclaimed entries expire or are revoked. Active entries never lapse by time. Release only through `ReleaseSafe`. | An active rollout's pods exist; dropping its entry frees nothing and under-counts (R2) |
| D23 | **No finalizer on ReleaseRequests.** The policy controller sweeps orphaned entries; only policies carry a finalizer (the ledger's). | Deleting a request never hangs; no reliance on garbage collection |
| D24 | **Strict FIFO per namespace, no backfill**, ties broken by name and UID. | No starvation; head-of-line blocking is bounded by `queueTimeout` |
| D25 | **Only planned pods offset a reservation** (`attributablePods`). In Phase C, BlueGreen attributes Green's planned pods only; promoted primary pods count twice until Phase D. | C24 found that unplanned Green growth would otherwise cancel the promotion reservation |
| D26 | **Audit mode writes no ledger entry and no finalizer.** The request shows `Approved` with reason `AuditMode` as a report. | Audit must never block or hold anything (D10) |
| D27 | **Completion rule for direct requests** (§4). BlueGreen success and rollback cannot be told apart until Phase D. | Without Flagger only Deployments and pods are visible |
| D28 | **The sweeper writes all changes of one pass in one CAS** (`Store.ApplyAll`, existing entries only). New entries go only through `Store.Apply`. | With one CAS per entry, sweeping a full ledger took 52 s; batched it takes 11 s |

Decisions D29–D35 were made in Phase D (2026-12-13), within the approved Phase D scope and the storage amendment.

| # | Decision | Reason |
|---|---|---|
| D29 | **The gate creates the ReleaseRequest itself** (operator gains `create` on `releaserequests`), named deterministically from the canary, the live revision and the target and primary UIDs. | Idempotent across retries and replicas without a lock (AT10, T25); the request is the audit trail of every gate decision |
| D30 | **The Canary is read, not watched**, through the uncached reader on each reconcile and gate call; Flagger requests are re-checked every 5 s only while promoting or finalising. | No dynamic informer; works when Flagger is absent (AT19); bounded load |
| D31 | **A terminal Canary phase counts only if it is newer than the ledger entry.** | Flagger keeps the previous rollout's `Succeeded` until it starts the next one |
| D32 | **Promoted primary pods are attributed by ReplicaSet creation time** (≥ the claim time, truncated to seconds), up to the planned count. | Flagger creates a new primary ReplicaSet on every promotion (random `flagger-id`); no Flagger API exposes the mapping (ends R18) |
| D33 | **The gate runs on every replica; `rollback` answers 200 only for a definite, enforce-mode refusal of the running revision.** Every doubt (errors, audit, unknown) means "no rollback". | Correctness comes from the ledger CAS (D12); a broken CapacityOps must never abort rollouts |
| D34 | **Storage preflight is a separate pure check, combined after capacity**, with its own result in `status.storage` and in the ledger evidence. Unknown and Unsupported never pass in enforce mode. | Storage amendment: an independent, extensible preflight; no ledger redesign |
| D35 | **Storage identity is the backing volume, not the claim name**; volume handles are hashed before they are stored. | Different claims can resolve to the same volume (S06); handles may be sensitive |
| D36 | **The rollback lever covers mid-rollout revisions whose Green becomes ready** (refused for storage, policy or capacity reasons that quota admission still admits). For a mid-rollout revision that does not fit quota, Flagger never calls the hook (§3), and CapacityOps cannot stop the target's own rollout without write access, which it must not have. It reports the change (the old request becomes `Superseded`, its reservation stays counted while its pods run), and managed targets must set a short `spec.progressDeadlineSeconds` (for example 60–120 s) so Flagger fails the rollout quickly. Preventing the template change itself is admission work (Phase E). **Narrows D11.** | Measured in Kind runs 2 and 3 and in the Flagger v1.45.0 source |

Decisions D37–D43 were made in Phase E (2026-12-13); the design record is [phase-e.md](phase-e.md).

| # | Decision | Reason |
|---|---|---|
| D37 | **Revision lock as a ValidatingAdmissionPolicy whose parameter is the ledger.** While a Deployment is the target of a `Reserved` or `Active` entry, its pod template cannot change and it cannot be deleted or re-created. The gate answers 200 at `confirm-rollout` only after a dry-run probe proves the lock is in force on the answering API server and a re-read shows the approved revision. **Resolves D36 / R5 / R30.** | Native admission suffices (CEL can read `params.status`); no webhook in any request path; holds while CapacityOps is down |
| D38 | **Audit requests follow the rollout to a terminal phase** (Deploying, then Completed, Failed or Superseded) from live Canary and Deployment state. | Phase D left them `Approved` |
| D39 | **Gate callers are verified against live pods** (source IP → Running pod in the Flagger namespace, selector and ServiceAccount), with a chart NetworkPolicy as a second layer. | Flagger 1.45.0 webhooks cannot carry credentials |
| D40 | **Break-glass grants live in `CapacityPolicy.spec.breakGlass`**, authorized by an admission policy (`requestedBy` = caller, RBAC `create` on the virtual resource `breakglasses` in the namespace), scoped to a namespace or one workload, expiring within 24 h, recorded in status and Events. | Works while CapacityOps is down; not grantable through workload annotations; no third CRD |
| D41 | **No admission webhook on the pod path.** Reservations stay logical. | It would put CapacityOps in production recovery's path; quota admission already enforces quota |
| D42 | **The Helm chart is the install path**: two replicas, gate on every replica, leader election for controllers, `maxUnavailable: 0`, PDB, soft topology spread; CRDs in templates with `helm.sh/resource-policy: keep`; admission policies are chart objects, so uninstall removes every guardrail. | Correctness stays with the ledger CAS (D12); uninstall cannot orphan enforcement |
| D43 | **Enforced Canaries must call the gate** (`require-gate` policy): in a namespace selected by an enforce-mode policy a Canary must reference the gate at `confirm-rollout` and `confirm-promotion`. | Otherwise editing the Canary bypasses CapacityOps |

## 10. Risks

| # | Risk | Evidence | Planned mitigation |
|---|---|---|---|
| R1 | **Stale approval**: quota availability changes between approval and scale-up | by design of point-in-time checks | **Phase C:** unclaimed approvals are revalidated on every reconcile and revoked when they no longer fit; `approvalTTL`; `CapacityConflict` for active ones. Phase D: re-check on each gate call |
| R2 | **Premature reservation release** for failed or superseded releases | E10: Green runs on after `Failed`; E9: quota freed about 3s after `Failed` | **Phase C:** `Releasing` state; removal only when `ReleaseSafe` holds (§6.2) |
| R3 | **Accounting race** between `ResourceQuota.status.used` and actual pods (admission charges synchronously, release lags deletion; the two cannot be read atomically) | terminating pods stay charged (E1) | list pods before reading quota; do not count terminating pods as consumed; any doubt counts twice, never zero times |
| R4 | **Audit mode when CapacityOps is down** | E11 | audit without a gate webhook (§7) |
| R5 | **Unapproved revision mid-rollout** | E7; Phase D Kind K06a/K06b | **Phase D:** aborted through the `rollback` hook when its Green becomes ready (K06b). A revision that does not fit is not reached by the hook (D36): its partial Green holds quota until the Deployment's progress deadline. **Phase E: resolved by the revision lock (D37)**: the template change is refused while the release is reserved (Kind E01) |
| R6 | **Manifest `replicas` bypass** | E8d | document the requirement; detect and report `CapacityConflict` |
| R7 | **Promotion cannot fit** after Green was approved (quota or demand changed) | E7, E10 | reserve `G + S` up front; re-check at `confirm-promotion` (holding works: E14b) |
| R8 | **Slow recovery after refused creates** (ReplicaSet backoff) | E3c, E10b | prevent refusals; do not assume freed quota is used immediately |
| R9 | **Onboarding needs 2×**: Flagger initialization runs the target and the new primary together | E1 timeline | document |
| R10 | **Unsynced quota limit** blocks decisions (`Unknown`) until the quota controller copies `spec.hard` to `status.hard` | envtest parity; admission source | normally seconds; reported with the limit's name |
| R11 | **Mutating admission webhooks** that change pod resources are invisible to the engine | by design | stated as an assumption in every result; Phase E may compare admitted pods with predictions |
| R12 | **Demand changes without a new revision** (LimitRange or RuntimeClass edits) | engine design | `DemandDigest`; LimitRange and RuntimeClass inputs re-read on every decision; LimitRange changes trigger re-evaluation (Phase C) |
| R13 | **Ledger size and write contention** on one `CapacityPolicy` object across many namespaces | D12 | 256 entries max; **measured:** a full ledger is 577,549 bytes (37% of etcd's 1.5 MiB limit). Every write rewrites it. Per-namespace sharding is the fallback (needs owner approval) |
| R14 | **`NextScaleUp` protects one step only**; production may need more during a long rollout | D14 | document; offer `Percentage`/`MaxReplicas`; Phase D can re-check at `confirm-promotion` |
| R15 | **Pod-level resources, DRA claims and explicit overhead** are `Unsupported`, so enforce mode blocks such workloads | engine scope | report clearly; model when needed |
| R16 | **Green HPA growth during analysis** is not reserved | D14 | reported as an assumption (`CandidateHPAGrowthNotReserved`); growth beyond the plan offsets nothing and raises `CandidateBeyondPlan` / `CapacityConflict` (Phase C, C24); re-check at promotion (Phase D) |
| R17 | **Direct requests are advisory.** Without a gate, a Deployment can roll out before approval, after expiry or after cancellation. A request cancelled while the Deployment controller is about to create pods has its unclaimed entry removed. | Phase C design | report it; Phase D gates Flagger; Phase E admission policies for unmanaged rollouts |
| R18 | **Promoted primary pods count twice** during a BlueGreen promotion in Phase C. This over-reserves capacity and may queue other releases. | D25, §6.6 | Phase D attributes promoted pods from the Canary status |
| R19 | **Clock skew between replicas** shifts the expiry of unclaimed entries | expiry uses the deciding replica's clock | keep node clocks in sync; TTLs are minutes |
| R20 | **Overlapping policy selectors are not refused at creation**; the affected namespaces block in enforce mode until fixed | D21 | `NamespaceConflict` condition and events; Phase E admission policy |
| R21 | **Stuck ledger finalizer** if the operator is removed before its policies | ledger finalizer | delete policies before uninstalling; manual removal (§6.9) drops logical reservations only |
| R22 | **Head-of-line blocking**: a large head blocks its namespace queue for up to `queueTimeout` | D24 | cancel or lower `queueTimeout`; position shown in `status.queuePosition` |
| R23 | **The gate is plain HTTP and any in-cluster pod can call it** until the Phase E NetworkPolicy | Phase D scope | **Phase E:** caller verification (D39) and the chart NetworkPolicy, proven with traffic on Kind (E15) |
| R24 | **`rollback` fails open**: if CapacityOps is down during an analysis, a mid-rollout revision that does not fit is not aborted | D33 | deliberate (a down operator must not abort rollouts); the revision is still reported on recovery |
| R25 | **Promoted-pod attribution relies on ReplicaSet creation time** and on Flagger creating a new primary ReplicaSet per promotion (true for v1.45.0) | D32, Flagger source | re-verify on every Flagger upgrade; a missed attribution only over-reserves; an offset is capped at the planned promotion pods |
| R26 | **Storage loader cost**: every decision lists PVCs in the namespace and all PVs and StorageClasses | `LoadStorage` | acceptable for small and medium clusters; cache PVs and StorageClasses if measurements require it |
| R27 | **BlueGreen with any shared writable claim always conflicts at promotion** in enforce mode | §5.10 | intended; such workloads need another release method or a future compatibility policy (§11.6) |
| R28 | **Storage checks are API-level only**; driver, attach/detach and node topology behaviour are not verified | §5.10 | stated in docs and status messages; VolumeAttachment and topology are future work |
| R29 | **Flagger API version drift**: the Canary is read unstructured from `flagger.app/v1beta1` | vendored CRD v1.45.0 | pin Flagger; re-run the Kind scenarios on upgrade |
| R30 | **Partial Green from a mid-rollout revision that does not fit** consumes quota (and may starve production HPA scale-up) until the target Deployment's progress deadline | Kind K06a | **Phase E: resolved by the revision lock (D37)** |

| R31 | **Admission parameters are per-API-server informers.** With several API servers, the lock may be visible on one before another | D37 | the probe proves visibility on the answering server; the gate re-reads the target; residual window is the informer lag of the other servers (typically milliseconds) |
| R32 | **Caller verification is as strong as the CNI's anti-spoofing**, and any pod that can run as Flagger's ServiceAccount in Flagger's namespace is trusted | D39 | restrict pod creation in the Flagger namespace; NetworkPolicy as a second layer |
| R33 | **An expired break-glass grant still unlocks while CapacityOps is down** (only the operator marks it Expired) | D40 | grants live at most 24 h; remove grants after use; events and API audit annotations record use |
| R34 | **Deployments without a Canary or request in an enforced namespace are unmanaged**; relabelling a namespace out of a policy needs only namespace update rights | §3.3 of phase-e.md | RBAC on namespaces; existing locks stay regardless of selectors |
| R35 | **Removing the chart or its admission policies removes every guardrail at once** (cluster administrators can always do this) | D42 | intended for safe uninstall; protect the chart's objects with RBAC |
| R36 | **After uninstall, Canaries that call the gate wait at `confirm-rollout`** | D42 | safe uninstall procedure (phase-e.md §8) |
| R37 | **The lock can delay an urgent fix** to a workload under release | D37 | break-glass (D40); end or fail the release; runbook in phase-e.md §6 |
| R38 | **Fail-closed window after an API server start.** Until the API server rediscovers the CapacityPolicy CRD, the revision-lock policy cannot resolve its `paramKind` and, with `failurePolicy: Fail`, denies every Deployment create, delete and template change outside `admission.excludedNamespaces`, managed or not ("failed to find resource referenced by paramKind"). Seen once on Kind (run 49159063503); measured at 0 s in run 49169601534 | D37, D41 | pods, scale, status and HPA are never matched, so scaling and pod recovery continue; system namespaces are excluded; the Kind API-outage test measures the window. Narrowing the policy to selected namespaces is a Phase F candidate |

## 11. Boundaries and future work

### 11.1 Four layers: calculation, reservation, admission, enforcement (D18)

| Layer | What it guarantees | Status |
|---|---|---|
| 1. **Capacity calculation** | a correct answer for a snapshot (§5) | implemented (Phase B) |
| 2. **Logical reservation** | CapacityOps-managed releases cannot be approved against the same capacity (ledger CAS, §6) | implemented (Phase C), for direct requests |
| 3. **Admission validation** | reserved revisions cannot change; status cannot be forged; enforced Canaries must call the gate; break-glass needs authorization | implemented (Phase E, D37, D40, D43) |
| 4. **Actual enforcement** | the cluster refuses consumption of reserved capacity | partial: only Kubernetes quota admission enforces anything |

A logical reservation alone guarantees nothing against non-participants. Two rules follow:
- **Prefer native admission where its guarantees suffice.** Phase E measured that a `ValidatingAdmissionPolicy` **can** read the ledger as its parameter (`params.status.reservations`), which is enough for the revision lock (D37). It cannot read quota usage or do arithmetic over live consumption, so it **cannot** replace the transactional reservation check, and two admission decisions are never atomic.
- **A validating admission webhook remains an option** for checks that need live usage, such as refusing a pod create that would eat reserved capacity. Its costs are latency, a failure mode on the pod path, and the risk of blocking production recovery. Phase E decided against it (D41).

### 11.2 OpenShift and shared quota (future)

No OpenShift dependency is added. The engine is ready for the following:

- **`ClusterResourceQuota`** becomes one constraint domain whose `Namespaces` is the set the quota selects. Its `status.total` gives hard and used, and `status.namespaces` gives per-namespace usage. **`AppliedClusterResourceQuota`** (the namespaced, read-only view) lets a namespace-scoped reader discover which cluster quotas apply. The domain model already evaluates any number of overlapping domains without summing them.
- **Shared quota across namespaces**: a domain covering several namespaces collects reservations and headroom from all of them (`Constraint.covers`). The ledger must then coordinate reservations across namespaces. With one policy per namespace (D15), two namespaces under different policies could share one cluster quota, so the ledger key must become the domain, not the policy. Phase C entries carry their domain IDs, so they can be re-keyed by domain later. **A compare-and-swap on one CapacityPolicy is not a transaction across several**: coordinating one shared domain across policies needs either one ledger object per shared domain (written with CAS, and counted by every policy whose namespaces it covers) or a single policy that governs all namespaces of the domain. Until then, a quota domain that spans namespaces governed by different policies must be reported `Unsupported` and must not receive the full guarantees of §6.10.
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

### 11.6 Storage protection (future phase, recorded by the Phase D amendment)

Phase D adds only the read-only preflight of §5.10. A separate Storage Protection phase may add:
- configurable, application-managed storage compatibility policies (for example "this RWX claim is safe for concurrent writers");
- native StatefulSet rollout protection (Phase D recognizes StatefulSet pods as storage users but does not gate StatefulSet rollouts);
- storage admission enforcement for pods that bypass the gate;
- atomic storage reservations (the ledger holds none for storage);
- VolumeAttachment lifecycle validation (attach and detach in progress);
- CSI topology and availability-zone restrictions;
- storage fencing;
- awareness of volume cloning and snapshots;
- application-specific compatibility hooks;
- GKE, EKS and OpenShift storage integration.
