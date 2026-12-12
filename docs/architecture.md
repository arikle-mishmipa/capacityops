# CapacityOps architecture

Status: **design baseline (Phase 0), corrected by Phase 1 measurements**. Sections marked *(planned)* are not implemented yet; see [PROJECT_STATUS.md](../PROJECT_STATUS.md).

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
      ADM[Admission serializer<br/>per-namespace mutex<br/>internal/reservation]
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
  ADM -- "write RR status<br/>(reservation persisted)" --> API
  RC -- "watch Canary (dynamic, if CRD exists)<br/>watch ResourceQuota, RR" --> API
```

| Package | Responsibility |
|---|---|
| `api/v1alpha1` | `CapacityPolicy` (cluster) and `ReleaseRequest` (namespaced) CRDs |
| `internal/capacity` | Pure calculation: effective pod demand, rollout stage demand, quota fit. No API calls, fully unit tested. |
| `internal/reservation` | Serialized admission: gathers inputs, calls the engine, persists decision and reservation in RR status |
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

## 5. Capacity calculation *(engine planned for Phase 2; formulas are the contract)*

All arithmetic uses `resource.Quantity`. No live CPU or memory metrics are used; only declared requests and limits, as quota admission sees them.

### 5.1 Effective pod demand `P(spec)` for resource `r`

This mirrors how quota admission charges a pod:

1. Apply admission defaults: a container with a limit but no request gets request = limit. A missing value is filled from `LimitRange` (`defaultRequest`, then `default`) of type `Container`.
2. `app = Σ containers + Σ restartable init containers (sidecars, restartPolicy: Always)`.
3. `init = max over non-restartable init container i of (request_i + Σ sidecars declared before i)`.
4. `P = max(app, init) + spec.overhead` (from the RuntimeClass, when it is set on the template).
5. `pods` = 1 per pod.

The same formula with limits gives `P_limits` for `limits.*` quotas.

### 5.2 Rollout demand (Blue/Green, Flagger kubernetes provider) *(revised after Phase 1)*

Let `N_p` be live primary replicas, `P_new` the Green template demand, and `N_g` the largest size Green can reach:

- target `spec.replicas` > 0 → that value;
- else no HPA → `N_p`;
- else the target HPA's `maxReplicas` (it starts at `minReplicas` but can grow during analysis).

| Stage | Additional demand over current usage |
|---|---|
| 1. Green | `G = N_g × P_new` |
| 2. Promotion (primary rolls while Green runs) | `S = N_p × P_new` |
| 3. Finalising (Green → 0) | ≤ 0 |

`Required = G + S`. With `surge.enabled=false`, `S = 0`.

**Why `S` is the full primary size and not `maxSurge`.** The Phase 0 formula was `maxSurge × P_new + N_p × max(0, P_new − P_old)`. It underestimates: old pods are charged to quota until they are gone, while the Deployment controller already counts them as removed. Measured peaks were baseline + Green + `N_p` new pods (600m, 900m, 700m in E1, E4, E8b), not baseline + Green + `maxSurge`. A refused create is also costly: the ReplicaSet controller backs off exponentially, so a promotion can stay stuck after quota frees (E10b). `S = N_p × P_new` avoids any refusal. It is conservative: a slower promotion would sometimes fit in less.

### 5.3 Protected HPA headroom `H`

For each HPA in the namespace whose target is **not** this release's Green target, using that target's current template demand `P_t`:

- `MaxReplicas`: `H += (maxReplicas − currentReplicas) × P_t`
- `Percent`: `H += min(maxReplicas − current, ceil(current × pct / 100)) × P_t`

For this release's own primary HPA use `max(P_old, P_new)` per resource, because it may scale with either template during promotion. Green growth is already inside `G`.

### 5.4 Fit test, per ResourceQuota

Every ResourceQuota in the namespace is enforced independently by admission, so every one must pass. For each quota `q` and each tracked resource `r` that the policy validates (`requests.cpu`/`cpu`, `requests.memory`/`memory`, `limits.*`, `pods`, `count/pods`):

```
Used_q(r) + Reserved_others(r) + H(r) + Required(r) ≤ Hard_q(r)
```

- `Used_q` comes from `status.used`, the quota controller's view. It already includes running pods.
- `Reserved_others` = Σ over **other** releases in `Approved`/`Deploying` of the *outstanding* reservation `max(0, Required_i − Consumed_i)`. `Consumed_i` = effective demand of release `i`'s own new pods (pods with the Green template hash plus new-hash primary pods) that already exist. A reservation therefore moves into `Used_q` as it is consumed and is never counted twice.
- `Available(r) = min_q(Hard_q − Used_q − Reserved_others)` is reported in status.
- A namespace without any ResourceQuota → `Fits` (no quota constraint), with reason "no ResourceQuota".

### 5.5 Unknown and Unsupported (fail-closed in enforce mode)

| Situation | Decision |
|---|---|
| API read error, target Deployment missing or UID mismatch | `Unknown` |
| Quota with `scopes`/`scopeSelector` (v1alpha1) | `Unsupported` |
| Quota tracks a resource the pods use but CapacityOps cannot model (extended resources, hugepages) | `Unsupported` |
| Quota tracks `requests.X`/`limits.X` and a container still lacks it after LimitRange defaulting (admission would reject the pod) | `Unsupported` |
| Mutating admission webhooks may change pod resources | not detectable, documented limitation |
| Several CapacityPolicies select the namespace | `Unsupported` (reason `PolicyConflict`); the effective mode is enforce if any of them enforces |

Object-count quotas other than pods (`count/replicasets.apps`, services, storage) are not evaluated and are listed as a limitation.

## 6. Admission, concurrency and reservations

- **Single decider.** Leader election is on. Only the leader makes admission decisions. A non-leader replica answers the webhook with HTTP 503, which Flagger treats as "not approved" and retries. The default is `replicas: 1`.
- **Serialized per namespace.** The webhook path and the reconcile path both call `reservation.Admit(namespace)` under one in-process per-namespace mutex. Inside it, ReleaseRequests are listed through the **uncached API reader**, so the decider always sees its own latest writes. The reservation is persisted in `status.reservation` (optimistic concurrency on `resourceVersion`) **before** HTTP 200 is returned.
- **Queue.** FIFO per namespace by `status.queuedAt` (strict, with no backfill, so large releases are not starved). `maxConcurrentRollouts` counts `Approved + Deploying`.
- **Release identity** *(revised after Phase 1)*. `spec.revision` is CapacityOps' own hash of the target Deployment's pod template plus tracked ConfigMaps and Secrets, read when the webhook arrives. The Flagger checksum is stored for information only. ReleaseRequest name = `<canary>-<revision>`. A revision released again after a terminal phase is a new attempt (suffix or reset; decide in Phase 3).
- **Idempotency.** Repeated webhook calls for the same revision get the same object. `Deploying` returns 200. `Approved` but not yet started is **re-evaluated** (own reservation excluded) before returning 200.
- **Supersede** *(revised)*. Detected by watching the target template, not the webhook: while gated or `Progressing`, Flagger does not tell us. A new revision moves the older request to `Superseded`. Its reservation is only dropped as in the next bullet.
- **Releasing a reservation** *(revised)*. The phase alone is not enough. Hold the reservation while the target has `spec.replicas > 0` or any pod of the release exists. A failed promotion leaves Green running.
- **Re-evaluation triggers.** ResourceQuota changes, ReleaseRequest changes, Canary and target Deployment changes, and a periodic requeue (30s). Pods are **not** watched cluster-wide; they are listed by selector during a decision.
- **Restart recovery.** All state is in RR status. There is no in-memory state except the mutex.
- **Honesty.** Reservations are *logical*. They do not stop unmanaged workloads from consuming quota. When `Used + Reserved` exceeds `Hard` for an approved release, set condition `CapacityConflict=True` and emit a Warning event. Nothing is evicted or modified.

## 7. Modes

| | audit | enforce |
|---|---|---|
| Fits | Approved | Approved |
| Insufficient / Unknown / Unsupported | Approved, `CapacityAvailable=False`, Warning event | Queued, webhook returns non-2xx |
| CapacityOps unreachable, gate configured on the Canary | rollout **held** | rollout held |

Phase 1 confirmed that a configured but unreachable `confirm-rollout` holds the rollout (E11). That contradicts "audit never blocks". **Proposed for Phase 3:** audit mode needs no gate webhook; CapacityOps observes Canary and Deployment objects and reports. Users add the `confirm-rollout` webhook only for enforcement. Running production workloads are never affected, because CapacityOps is not in their data or admission path.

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

## 10. Risks to resolve in Phases 2–3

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
