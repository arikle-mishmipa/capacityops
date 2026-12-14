# CapacityOps

> **Status: early development (roadmap Phase D of A–G complete, on branch `feature/phase-d`).** CapacityOps now gates Flagger Blue/Green releases: in enforce mode a release that does not fit the namespace quota, or that would share persistent storage unsafely, is held before Green is scaled up, and it proceeds automatically when capacity returns. This was verified on Kind with real Flagger in GitHub Actions. Admission enforcement and the Helm chart are **not implemented yet**, reservations are logical (they hold no Kubernetes quota), and a revision pushed mid-rollout that does not fit cannot be stopped. So CapacityOps protects only releases that go through the Flagger gate. See [PROJECT_STATUS.md](PROJECT_STATUS.md) for what works and what has been tested.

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

## How it works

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
- Works without Flagger: submit a `ReleaseRequest` directly and wait for it to be `Approved`. With Flagger, the gate creates the request itself.
- Storage preflight: a release whose pods would share a writable `ReadWriteOnce`, `ReadWriteOncePod` or `ReadWriteMany` volume with running pods (StatefulSet pods included) is queued in enforce mode and reported in audit mode. Storage that cannot be identified is `Unknown`, never safe.
- Audit mode (the default) only reports and needs no gate webhook, so it can never hold a rollout. Enforce mode queues releases.

The full design, calculation formulas and decisions are in [docs/architecture.md](docs/architecture.md).

## Implemented vs planned

| Capability | Status |
|---|---|
| CRD schemas, defaults, validation, printer columns | ✅ implemented and envtest-tested |
| Capacity engine: per-pod charge, rollout stages, HPA protection modes, overlapping and scoped quotas, structured decisions, release identity | ✅ implemented (Phase B); unit-tested and compared with real quota admission in envtest |
| Reservation ledger (compare-and-swap in `CapacityPolicy.status`), FIFO queue, expiry, revocation, crash recovery, controller for direct ReleaseRequests | ✅ implemented (Phase C); tested in envtest, including concurrent deciders and two running managers. Reservations are logical and do not hold quota |
| Flagger gate (`confirm-rollout`, `confirm-promotion`, `rollback`) and Canary lifecycle: claim, completion, rollback, promoted-pod attribution | ✅ implemented (Phase D); tested in envtest with the Flagger v1.45.0 Canary CRD and on Kind with real Flagger in GitHub Actions |
| Storage preflight: shared RWO/RWOP/RWX volumes between a release and running pods, by volume identity | ✅ implemented (Phase D), read-only, API-level only (no driver behaviour, no application data compatibility) |
| Admission guardrails (revision lock, status integrity, gate wiring), authorized break-glass, gate caller verification and NetworkPolicy | ✅ implemented (Phase E) with native `ValidatingAdmissionPolicy`; envtest and Kind (see PROJECT_STATUS). No webhook on the pod path: reservations still hold no quota |
| Helm chart (two replicas, leader election, PDB, NetworkPolicy, admission policies), multi-arch image with SBOM and scan | ✅ implemented (Phase E); install, upgrade, failed upgrade, rollback, uninstall and reinstall tested on Kind; amd64 and arm64 started on real nodes. Images are not published yet |
| Metrics and the T01–T25 regression suite | 🛠 planned (Phase F) |
| Kind lab and measurements of Flagger **without** CapacityOps | ✅ implemented and run (Phase 1) |
| Experiments B and C **with** CapacityOps (Kind, GitHub Actions) | ✅ run in Phase D (see PROJECT_STATUS) |
| GKE validation | 🛠 planned (Phase G) |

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

## Flagger Canary with the CapacityOps gate (enforce mode)

The gate is served only inside the cluster, by the `capacityops-gate` ClusterIP Service. Add three webhooks to a Blue/Green Canary whose namespace is governed by an `enforce` policy:

```yaml
apiVersion: flagger.app/v1beta1
kind: Canary
metadata: {name: podinfo, namespace: shop}
spec:
  provider: kubernetes
  targetRef: {apiVersion: apps/v1, kind: Deployment, name: podinfo}
  service: {port: 9898}
  analysis:
    interval: 10s
    threshold: 2
    iterations: 6
    webhooks:
      - {name: capacity-gate, type: confirm-rollout, url: http://capacityops-gate.capacityops-system/gate/confirm-rollout}
      - {name: capacity-promotion, type: confirm-promotion, url: http://capacityops-gate.capacityops-system/gate/confirm-promotion}
      - {name: capacity-abort, type: rollback, url: http://capacityops-gate.capacityops-system/gate/rollback}
```

- `confirm-rollout` answers 200 only when the ledger holds a reservation for the target's live revision; otherwise Flagger stays `Waiting` and asks again every interval.
- `confirm-promotion` holds the promotion if it no longer fits, without touching production.
- `rollback` aborts a revision pushed mid-rollout that CapacityOps refuses, once Flagger reaches the hook (only after that revision's Green is ready; see the requirements below). If CapacityOps is down, it never aborts.

Why a release waits:

```bash
kubectl get releaserequests -n shop -o wide
kubectl describe releaserequest -n shop <name>
```

While a release is reserved, the target's pod template is **locked** by an admission policy: a new revision (from kubectl, Flux or anything else) is refused until the release ends, then applied and gated normally. Scaling, status and production recovery are never blocked. In an enforce-mode namespace, a Canary must keep the gate hooks.

Break-glass: an authorized, scoped, expiring grant in the CapacityPolicy lifts the lock for one namespace or workload ([runbook](docs/phase-e.md#6-break-glass-d40-and-recovery-runbook)).

## Requirements for managed workloads (from Phase 1)

- Omit `spec.replicas` from the Canary target manifest. Re-applying it creates Green pods without asking the gate.
- A revision pushed while a rollout is `Progressing` is not gated again by Flagger. With the chart's revision lock (Phase E) such a push is refused at admission while the release is reserved; GitOps tools retry and apply it once the release ends.
- Keep a moderate `spec.progressDeadlineSeconds` on the target Deployment: Flagger fails a stuck Green only at the Deployment's progress deadline (default 600 s). It is no longer the only protection against mid-rollout revisions.
- The lock lifts a few seconds after Flagger reports `Succeeded` (4 s measured), once Green's pods are gone. A change in that window is refused once and applied on the GitOps tool's next retry.
- Right after a Kubernetes API server restart, the lock policy may refuse Deployment template changes in every non-excluded namespace until the API server has rediscovered the CapacityPolicy CRD (risk R38; measured at 0 s in the last run). Pods, scaling and HPA are never affected.

## Install (Helm)

Kubernetes 1.30 or later (ValidatingAdmissionPolicy). Images are not published yet: build one (`make docker-build IMG=...`) and push it to your registry.

```bash
helm install capacityops ./charts/capacityops -n capacityops-system --create-namespace \
  --set image.repository=<registry>/capacityops --set image.tag=<tag>
helm upgrade capacityops ./charts/capacityops -n capacityops-system --reuse-values   # upgrades CRDs too
helm uninstall capacityops -n capacityops-system   # removes every admission policy; keeps CRDs, policies, requests
```

The CRDs carry `helm.sh/resource-policy: keep`. Safe uninstall with active releases, CRD lifecycle and every value: [docs/phase-e.md](docs/phase-e.md#8-helm-chart).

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
