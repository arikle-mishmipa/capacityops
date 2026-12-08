# CapacityOps

> **Status: early development (Phase 0 of 8).** The CRD contract and architecture are defined. The controller, capacity engine, Flagger adapter and Helm chart are **not implemented yet**. See [PROJECT_STATUS.md](PROJECT_STATUS.md) for what works today and what has been tested.

CapacityOps is a lightweight Kubernetes operator that stops progressive-delivery rollouts from **starting** when the namespace `ResourceQuota` cannot hold them. It also protects the capacity that existing production workloads need to scale out.

## The problem

A Blue/Green rollout briefly runs two copies of an application. Under a namespace quota, Flagger scales up the Green deployment without knowing whether it fits. When it does not:

- Green pods are rejected at admission (`exceeded quota`), and the rollout stalls until it times out.
- Green pods that *were* admitted consume the quota the production HPA needs, so a release can degrade production.

**PriorityClass and Cluster Autoscaler don't solve this.** Quota is enforced at API admission, before scheduling. Extra nodes never admit a pod that exceeds quota, and preemption only re-orders pods that were already admitted.

## How it works (design)

```mermaid
sequenceDiagram
  participant F as Flagger
  participant C as CapacityOps
  participant K as Kubernetes API
  F->>C: confirm-rollout (name, namespace, checksum)
  C->>K: create/get ReleaseRequest (idempotent per revision)
  C->>K: read ResourceQuota, LimitRange, Deployments, Pods, HPAs
  C->>C: peak demand = Green + promotion surge,<br/>plus HPA headroom and other reservations
  alt fits
    C->>K: persist Approved + logical reservation
    C-->>F: 200, Flagger scales Green
  else does not fit (enforce mode)
    C->>K: Queued + human-readable reason
    C-->>F: 403, Flagger stays Waiting and retries every interval
  end
```

- Two CRDs: `CapacityPolicy` (cluster-scoped: namespace selector, audit/enforce mode, HPA headroom, surge, concurrency, TTLs) and `ReleaseRequest` (namespaced: one per release revision).
- Works without Flagger: submit a `ReleaseRequest` directly and wait for it to be `Approved`.
- Audit mode (the default) only reports. Enforce mode queues releases.

The full design, calculation formulas and decisions are in [docs/architecture.md](docs/architecture.md).

## Implemented vs planned

| Capability | Status |
|---|---|
| CRD schemas, defaults, validation, printer columns | ✅ implemented and envtest-tested |
| Capacity engine (sidecars, init, overhead, LimitRange, multiple quotas) | 🛠 planned (Phase 2) |
| Release lifecycle, queue, reservations, Flagger adapter | 🛠 planned (Phase 3) |
| Helm chart, multi-arch image, CI | 🛠 planned (Phase 5) |
| Kind experiments and GKE validation with measured results | 🛠 planned (Phases 1, 6, 7) |

## Development

```bash
make manifests generate   # regenerate CRDs, RBAC and deepcopy
make test                 # unit tests + envtest
make lint
make build
```

Requires Go 1.27 (see [CLAUDE.md](CLAUDE.md) for pinned tool versions).
