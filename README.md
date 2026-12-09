# CapacityOps

> **Status: early development (Phase 1 of 8 complete).** The CRD contract, architecture and a reproducible lab that measures the problem exist. The controller, capacity engine, Flagger adapter and Helm chart are **not implemented yet**, so CapacityOps cannot protect a cluster today. See [PROJECT_STATUS.md](PROJECT_STATUS.md) for what works today and what has been tested.

CapacityOps is a lightweight Kubernetes operator that stops progressive-delivery rollouts from **starting** when the namespace `ResourceQuota` cannot hold them. It also protects the capacity that existing production workloads need to scale out.

## The problem

A Blue/Green rollout briefly runs two copies of an application. Under a namespace quota, Flagger scales up the Green deployment without knowing whether it fits. When it does not:

- Green pods are rejected at admission (`exceeded quota`), and the rollout stalls until it times out.
- Green pods that *were* admitted consume the quota the production HPA needs, so a release can degrade production.

**PriorityClass and Cluster Autoscaler don't solve this.** Quota is enforced at API admission, before scheduling. Extra nodes never admit a pod that exceeds quota, and preemption only re-orders pods that were already admitted.

## The problem, measured

Flagger 1.45.0 Blue/Green **without** CapacityOps, on Kind ([full results and evidence](docs/experiments/phase1/README.md)):

| Situation | What happened |
|---|---|
| Quota fits only part of Green | 2 of 3 Green pods created, quota full, rollout `Failed` after the 60s progress deadline |
| Green leaves 1 pod free, production HPA wants 2 more | production **stuck at 3 of 4** and the rollout **frozen**: a deadlock |
| Green leaves nothing free | production scale-up delayed from 2s to 84s |
| Green fits, promotion does not | rollout `Failed`, **Green keeps running**, production can be left half-updated |

A refusing `confirm-rollout` webhook held Green at zero for 240s with no rollback, and the rollout succeeded once approved. That is the hook CapacityOps will use. After-CapacityOps results do not exist yet.

## How it works (design, not implemented)

```mermaid
sequenceDiagram
  participant F as Flagger
  participant C as CapacityOps
  participant K as Kubernetes API
  F->>C: confirm-rollout (name, namespace, checksum)
  C->>K: hash the target pod template = revision<br/>create/get ReleaseRequest
  C->>K: read ResourceQuota, LimitRange, Deployments, Pods, HPAs
  C->>C: peak demand = Green + new production pods,<br/>plus HPA headroom and other reservations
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
| Kind lab and measurements of Flagger **without** CapacityOps | ✅ implemented and run (Phase 1) |
| Experiments **with** CapacityOps, GKE validation | 🛠 planned (Phases 6, 7) |

## Requirements for managed workloads (from Phase 1)

- Omit `spec.replicas` from the Canary target manifest. Re-applying it creates Green pods without asking the gate.
- A revision pushed while a rollout is `Progressing` is not gated again by Flagger.

## Reproduce the experiments

```bash
./lab/kind/up.sh        # disposable Kind cluster with its own kubeconfig
./lab/kind/run-all.sh   # about 60 minutes, then checks every finding
./lab/kind/down.sh      # remove everything
```

Single experiments and details: [lab/kind](lab/kind/README.md).

## Development

```bash
make manifests generate   # regenerate CRDs, RBAC and deepcopy
make test                 # unit tests + envtest
make lint
make build
```

Requires Go 1.27 (see [CLAUDE.md](CLAUDE.md) for pinned tool versions).
