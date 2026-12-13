# CapacityOps

> **Status: early development (roadmap Phase C of A–G complete).** The CRD contract, a tested capacity engine, the authoritative reservation ledger and the release controller for directly submitted ReleaseRequests exist and are tested against a real API server (envtest). The Flagger gate, admission enforcement and the Helm chart are **not implemented yet**. A reservation is logical: it keeps CapacityOps-managed releases from double-booking quota, but holds no Kubernetes quota and does not stop other workloads. So CapacityOps **does not protect a cluster today**. See [PROJECT_STATUS.md](PROJECT_STATUS.md) for what works and what has been tested.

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

## How it works (design; only the calculation is implemented)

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
    C->>K: write reservation to the ledger (CAS), then Approved
    C-->>F: 200, Flagger scales Green
  else does not fit (enforce mode)
    C->>K: Queued + human-readable reason
    C-->>F: 403, Flagger stays Waiting and retries every interval
  end
```

- Two CRDs: `CapacityPolicy` (cluster-scoped: namespace selector, audit/enforce mode, which resources to check, production HPA protection, whether promotion is reserved, concurrency, TTLs) and `ReleaseRequest` (namespaced: one per release revision, immutable after creation).
- The engine charges pods exactly as quota admission does (sidecars, init containers, RuntimeClass overhead, LimitRange defaults, ephemeral storage, extended resources), evaluates every overlapping quota on its own, and checks every rollout stage: Green, promotion, rollback and cleanup. Anything it cannot model makes the answer `Unknown` or `Unsupported`, never `Fits`.
- An approval means *quota admission would accept the pods*, not that the pods will be scheduled on a node.
- Works without Flagger: submit a `ReleaseRequest` directly and wait for it to be `Approved`.
- Audit mode (the default) only reports and needs no gate webhook, so it can never hold a rollout. Enforce mode queues releases.

The full design, calculation formulas and decisions are in [docs/architecture.md](docs/architecture.md).

## Implemented vs planned

| Capability | Status |
|---|---|
| CRD schemas, defaults, validation, printer columns | ✅ implemented and envtest-tested |
| Capacity engine: per-pod charge, rollout stages, HPA protection modes, overlapping and scoped quotas, structured decisions, release identity | ✅ implemented (Phase B); unit-tested and compared with real quota admission in envtest |
| Reservation ledger (compare-and-swap in `CapacityPolicy.status`), FIFO queue, expiry, revocation, crash recovery, controller for direct ReleaseRequests | ✅ implemented (Phase C); tested in envtest, including concurrent deciders and two running managers. Reservations are logical and do not hold quota |
| Flagger gate and rollout lifecycle | 🛠 planned (Phase D) |
| Admission enforcement, HA, Helm chart, multi-arch image | 🛠 planned (Phase E) |
| Metrics and the T01–T25 regression suite | 🛠 planned (Phase F) |
| Kind lab and measurements of Flagger **without** CapacityOps | ✅ implemented and run (Phase 1) |
| Experiments **with** CapacityOps, GKE validation | 🛠 planned (Phases D–G) |

## CapacityPolicy example

```yaml
apiVersion: capacity.capacityops.io/v1alpha1
kind: CapacityPolicy
metadata:
  name: default
spec:
  namespaceSelector:
    matchLabels:
      capacityops.io/governed: "true"
  mode: audit                 # audit (default) | enforce
  resources:                  # dimensions to check; all default to true
    cpu: true
    memory: true
    ephemeralStorage: true
    pods: true
    limits: true
  hpaProtection:
    mode: NextScaleUp         # None | NextScaleUp (default) | MaxReplicas | FixedReplicas | Percentage
  promotion:
    reserve: true             # also reserve promotion, rollback and cleanup demand
  maxConcurrentRollouts: 1
```

## ReleaseRequest example (direct, without Flagger)

```yaml
apiVersion: capacity.capacityops.io/v1alpha1
kind: ReleaseRequest
metadata:
  name: app-v2
  namespace: shop
spec:
  target:
    name: app                 # Green (Flagger target) or the Deployment to roll
  baseline:
    name: app-primary         # production workload (BlueGreen)
  strategy: BlueGreen
```

```sh
kubectl get releaserequests -A                 # phase, reason, queue position, limiting constraint
kubectl describe releaserequest app-v2 -n shop # conditions, per-quota numbers, events
kubectl get capacitypolicies                   # mode, governed namespaces, ledger entries
```

A request is authorized only while the policy's ledger holds a valid entry for it (architecture §6.5). Its status is a report.

`NextScaleUp` protects the HPA's next scale-up step, computed from its real `behavior`. It is limited protection: it does not guarantee that production can grow to `maxReplicas` during a rollout. Use `Percentage`, `FixedReplicas` or `MaxReplicas` for more.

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
make test                 # lab-guard tests, unit tests, envtest (incl. quota admission parity)
make test-race            # the same Go tests with the race detector
make lint
make build
```

Requires Go 1.27 (see [CLAUDE.md](CLAUDE.md) for pinned tool versions).
