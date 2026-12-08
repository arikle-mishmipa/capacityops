# CapacityOps architecture

Status: **design baseline (Phase 0)**. Sections marked *(planned)* are not implemented yet; see [PROJECT_STATUS.md](../PROJECT_STATUS.md).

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

## 3. Flagger contract (verified against Flagger v1.45.0 source and docs, 2026-12-09)

Sources: docs.flagger.app/usage/webhooks, docs.flagger.app/tutorials/kubernetes-blue-green, `pkg/controller/scheduler.go`, `scheduler_hooks.go`, `webhook.go`, `pkg/apis/flagger/v1beta1/{canary,status}.go` on `main`.

- `confirm-rollout` is called **before** the canary (Green) Deployment is scaled up from zero (`runConfirmRolloutHooks` runs before `ScaleFromZero`). The primary is not affected.
- Request: `POST` JSON `{name, namespace, phase, checksum, metadata?}`. `metadata` is `map[string]string`.
- Approve: HTTP status **≤ 202**. Any other status keeps the canary in phase `Waiting`. Flagger records a "Halt … waiting for approval" event and calls again every analysis `interval` (default 60s). The default webhook `timeout` is 10s.
- While the canary is `Waiting`, **neither `progressDeadlineSeconds` nor the failure `threshold` is evaluated**: the gate holds indefinitely and does not roll back. This is why CapacityOps can queue without keeping HTTP connections open.
- `checksum` = hash of the Canary's `status.lastAppliedSpec` and `status.trackedConfigs`. It changes for each new target revision or tracked ConfigMap or Secret change. CapacityOps uses it as the **release revision**.
- After approval: `Progressing` (analysis iterations; the kubernetes provider defaults to 10 iterations) → optional `confirm-promotion` → `Promoting` (canary spec copied to primary, so the **primary rolls**) → `Finalising` (canary scaled to 0) → `Succeeded`. On failure the canary is scaled to 0 and the phase becomes `Failed`.
- The `post-rollout` hook receives phase `Succeeded` or `Failed` explicitly. The Canary `status.phase` is the primary signal CapacityOps watches.
- To be measured in Phase 1: the exact Green replica count after `ScaleFromZero`, and when `lastAppliedSpec` changes relative to the first `confirm-rollout` call.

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

Only `Approved` and `Deploying` hold a reservation. Terminal phases release it immediately. An `Expired` request for a revision Flagger asks about again is reset to `Requested` and re-evaluated, so it does not reuse the old reservation.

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

### 5.2 Rollout demand (Blue/Green, Flagger kubernetes provider)

Let `N_g` be the Green replicas, `N_p` the primary replicas, `s` = primary `maxSurge` resolved against `N_p` (percent rounds up), `P_new` = Green template demand and `P_old` = current primary template demand.

| Stage | Additional demand over current usage |
|---|---|
| 1. Green scale-up | `G = N_g × P_new` |
| 2. Promotion (primary rolls to new spec while Green still runs) | `S = s × P_new + N_p × max(0, P_new − P_old)` (per resource) |
| 3. Finalising (Green → 0) | ≤ 0 |

`Required = G + S`: the peak is stage 2, because Green is scaled down only after promotion. With `surge.enabled=false`, `S = 0`. For `pods`, `S = s`.

### 5.3 Protected HPA headroom `H`

For each HPA in the namespace whose target is **not** this release's Green target, using that target's current template demand `P_t`:

- `MaxReplicas`: `H += (maxReplicas − currentReplicas) × P_t`
- `Percent`: `H += min(maxReplicas − current, ceil(current × pct / 100)) × P_t`

Excluding the release's own target avoids double counting with `G`.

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
- **Idempotency.** ReleaseRequest name = `<canary>-<checksum[:10]>` plus labels for the canary and checksum. Repeated webhook calls `Get` the same object. An already `Approved`/`Deploying` request returns 200 without a new evaluation or reservation.
- **Supersede.** A new checksum for the same canary moves older non-terminal requests to `Superseded` and releases their reservations.
- **Re-evaluation triggers.** ResourceQuota changes (the quota controller updates `status.used` when pods change), ReleaseRequest changes, Canary changes, and a periodic requeue (30s) for queued or approved requests (TTL and queue timeouts). Pods are **not** watched cluster-wide, to keep memory low. They are listed by selector during a decision.
- **Restart recovery.** All state is in RR status. There is no in-memory state except the mutex, so a restarted leader recomputes everything from the API.
- **Honesty.** Reservations are *logical*. They do not stop unmanaged workloads or kubectl users from consuming quota. When `Used + Reserved` exceeds `Hard` for an approved release, CapacityOps sets condition `CapacityConflict=True` and emits a Warning event. It does not evict or modify anything.

## 7. Modes

| | audit | enforce |
|---|---|---|
| Fits | Approved | Approved |
| Insufficient / Unknown / Unsupported | Approved, `CapacityAvailable=False`, Warning event | Queued, webhook returns non-2xx |
| CapacityOps unreachable (Flagger side) | Flagger gate Waiting (webhook call fails) | same |

When the operator is unreachable, Flagger cannot get approval in either mode. Only **new managed rollouts** are held. Running production workloads are unaffected because CapacityOps is never in their data or admission path. To bypass the gate, remove the webhook from the Canary.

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
| D2 | Decisions only in the leader, per-namespace mutex, uncached reads | Simplest correct serialization; no distributed lock protocol |
| D3 | Reservation stored in RR status, outstanding = required − consumed | Survives restarts; no double counting as pods appear |
| D4 | Scoped quotas → Unsupported in v1alpha1 | Correctness over coverage; fail-closed in enforce |
| D5 | No pod watch; quota `status.used` + periodic requeue | Low memory on small clusters |
| D6 | Policy conflict → Unsupported | Avoids implicit precedence rules |
| D7 | Go toolchain pinned to 1.27.4 (`go 1.26.0` minimum); golangci-lint v2.15.0 | v2.13.1 cannot read Go 1.27 export data |
