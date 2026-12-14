# CapacityOps

**Predictive capacity protection for Kubernetes Blue/Green releases.** CapacityOps holds a managed release back when the namespace quota cannot hold it *and* the headroom that production needs to scale.

**CapacityOps v1.0.0-alpha.1 | First Public Technical Preview**

[![Tests](https://github.com/arikle-mishmipa/capacityops/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/arikle-mishmipa/capacityops/actions/workflows/test.yml?query=branch%3Amain)
[![Lint](https://github.com/arikle-mishmipa/capacityops/actions/workflows/lint.yml/badge.svg?branch=main)](https://github.com/arikle-mishmipa/capacityops/actions/workflows/lint.yml?query=branch%3Amain)

| | |
|---|---|
| **Project status** | Experimental, **not recommended for production use** |
| **Latest release** | [`v1.0.0-alpha.1`](https://github.com/arikle-mishmipa/capacityops/releases/tag/v1.0.0-alpha.1), a public technical preview (pre-release), published 2026-12-14 as source code only |
| **Tested with** | Kubernetes 1.34 (Kind, GitHub Actions) and a 1.37 API server (envtest); Flagger 1.45.0, Blue/Green, `provider: kubernetes`. Other versions are untested ([compatibility](docs/compatibility.md)) |
| **Installation** | from source only; no published image and no Helm chart in this release ([quick start](docs/quickstart.md)) |
| **Licence** | no open-source licence is granted; see [NOTICE.md](NOTICE.md) |

> **Experimental. For isolated technical evaluation only: do not install this release in production, or in a shared or untrusted cluster.**
>
> - The gate is **not authenticated**.
> - No gate **NetworkPolicy** is included.
> - There is **no mid-rollout revision locking**.
> - Reservations are **logical**; they are not enforced Kubernetes quota reservations.
> - **Unmanaged workloads can consume reserved capacity.**
> - Persistent storage validation does **not** guarantee application-level data integrity.
>
> Details: [KNOWN_ISSUES.md](KNOWN_ISSUES.md).

## The problem

A Blue/Green release briefly runs two copies of an application. In a namespace with a `ResourceQuota`, Flagger scales up the new copy (Green) without knowing whether it fits:

- If only part of Green fits, the admitted Green pods take the remaining quota and the release stalls until it times out.
- While they hold that quota, the **production HPA cannot add pods**: quota admission refuses them, even under load.

Neither Kubernetes nor Flagger prevents this on its own:

- **`ResourceQuota`** refuses pods one at a time when they are created. It cannot say in advance whether a whole release, its promotion and production's next scale-up fit together.
- **Flagger** checks metrics *after* Green is running. It has no notion of namespace quota.
- **PriorityClass and Cluster Autoscaler** act on scheduling, after admission. Extra nodes never admit a pod that exceeds quota, and preemption only reorders pods that quota already admitted.

## What CapacityOps does

CapacityOps answers Flagger's `confirm-rollout` webhook. Before Green is scaled up, it computes the release's peak demand at every stage, adds the headroom production needs for its next HPA scale-up, and checks the total against every `ResourceQuota` in the namespace. If it fits, CapacityOps records a reservation and answers 200. Otherwise it queues the release with a readable reason and answers 403, and Flagger keeps waiting. When capacity returns, the release continues on its own.

```mermaid
flowchart LR
  dev[Developer] --> git[Git repository]
  git --> gitops[GitOps controller]
  gitops -->|new revision| tgt[Target Deployment]
  flagger[Flagger] -->|confirm-rollout / confirm-promotion / rollback| gate[CapacityOps gate]
  subgraph CapacityOps
    gate --> ctrl[ReleaseRequest controller]
    ctrl --> engine[Capacity engine]
    ctrl --> storage[Storage preflight]
    ctrl --> ledger[(Reservation ledger<br/>CapacityPolicy.status)]
  end
  engine -.reads.-> k8s[(Kubernetes API:<br/>ResourceQuota, LimitRange,<br/>Deployments, Pods, HPA, PVC/PV)]
  storage -.reads.-> k8s
  flagger -->|scales Green only after 200| tgt
```

More diagrams (release lifecycle, protection comparison, storage checks): [docs/diagrams.md](docs/diagrams.md).

## Measured result

Production HPA under real load, Flagger 1.45.0 alone versus Flagger with CapacityOps. One trial per case on a one-node Kind cluster in GitHub Actions: run [49328449886](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328449886), tested commit `1a05eca93172c0822dde1759c9351ffb8cb7d214`.

| | Flagger alone | Flagger + CapacityOps |
|---|---|---|
| Production replicas available (HPA wanted 5) | 3 | **5** |
| Seconds production was below the HPA's desired count | 115 | **5** (one sample interval) |
| Pod creations refused by quota | 16 | **0** |
| HTTP errors | 0 | 0 |
| Release outcome | Flagger failed the release | release queued, then promoted after the quota was raised |

In this scenario, time below the desired replica count fell by about 95.7% and quota-refused pod creations by 100%. HTTP errors were zero in both cases, so this experiment shows **no** effect on errors or availability as users see it. Its cost is release delay: the release waited until capacity existed. An earlier run on a commit with older dependencies measured 120 s versus 5 s. Setup, method, both runs and their limits: [docs/benchmarks.md](docs/benchmarks.md).

## Capabilities in this release

| Capability | Notes |
|---|---|
| **Capacity engine** | Charges each pod as quota admission does: init containers, sidecars, pod overhead, LimitRange defaults, CPU, memory, ephemeral storage, pod count, requests and limits. Evaluates every overlapping quota separately. Compared with the real kube-apiserver quota admission in envtest. |
| **Rollout stages** | Green, promotion, rollback and cleanup demand are computed; the peak is what must fit. |
| **Production HPA headroom** | `NextScaleUp` (default; follows the HPA's real `behavior`), `MaxReplicas`, `FixedReplicas`, `Percentage`. |
| **Reservation ledger** | Durable, in `CapacityPolicy.status`, written only by compare-and-swap on `resourceVersion`. Concurrent releases cannot be approved against the same capacity. |
| **Queue** | FIFO per namespace, automatic re-evaluation when quota, usage or reservations change, queue timeout, approval expiry. |
| **Flagger integration** | `confirm-rollout`, `confirm-promotion` and `rollback` webhooks; follows the Canary through promotion, failure and supersession, then releases the reservation. |
| **Storage preflight** | Holds a release whose pods would share a writable RWO, RWOP or RWX volume with running pods, StatefulSet pods included; compares volume identity, not claim names. API-level only. |
| **Audit and enforce modes** | Audit (default) reports and never blocks; enforce queues. |
| **Fail closed** | Anything the engine cannot model returns `Unknown` or `Unsupported`, never `Fits`. |
| **Observability** | Status conditions, Events, printer columns, structured logs. |
| **Without Flagger** | Submit a `ReleaseRequest` directly; it is advisory (nothing stops a Deployment that does not wait for it). |

**Not in this release**: Helm chart, published container image, admission-level revision locking, gate authentication, gate NetworkPolicy, break-glass grants, high availability, metrics contract. Some of these exist on an unmerged development branch; none of them are part of v1.0.0-alpha.1. See the [roadmap](ROADMAP.md).

## Install from source

On a disposable Kind cluster only. There is no published image and no Helm chart.

```bash
git clone https://github.com/arikle-mishmipa/capacityops.git && cd capacityops
git checkout v1.0.0-alpha.1
./lab/kind/up.sh                                   # one-node Kind cluster and Flagger 1.45.0
export KUBECONFIG="$PWD/lab/kind/out/kubeconfig"
docker build -t capacityops:dev .
kind load docker-image capacityops:dev --name capacityops
make kustomize
bin/kustomize build config/default \
  | sed 's#image: controller:latest#image: capacityops:dev#' \
  | kubectl apply --server-side -f -
kubectl -n capacityops-system rollout status deploy/capacityops-controller-manager --timeout=180s
```

[docs/quickstart.md](docs/quickstart.md) continues from here with prerequisites, a blocked release, its automatic recovery and cleanup. To see the evidence without a cluster of your own, fork the repository and run the **Kind e2e** workflow.

## Configure

A minimal policy:

```yaml
apiVersion: capacity.capacityops.io/v1alpha1
kind: CapacityPolicy
metadata:
  name: shop
spec:
  namespaceSelector:
    matchLabels: {capacityops.io/governed: "true"}
  mode: enforce               # audit (default) | enforce
  hpaProtection: {mode: NextScaleUp}
  promotion: {reserve: true}
  maxConcurrentRollouts: 1
```

Add the gate to a Blue/Green Canary in a governed namespace:

```yaml
  analysis:
    webhooks:
      - {name: capacity-gate, type: confirm-rollout, url: "http://capacityops-gate.capacityops-system/gate/confirm-rollout"}
      - {name: capacity-promotion, type: confirm-promotion, url: "http://capacityops-gate.capacityops-system/gate/confirm-promotion"}
      - {name: capacity-abort, type: rollback, url: "http://capacityops-gate.capacityops-system/gate/rollback"}
```

See why a release waits:

```bash
kubectl get releaserequests -A
kubectl describe releaserequest <name> -n <namespace>
```

## Supported and unsupported

| Supported in this preview | Not supported |
|---|---|
| Flagger 1.45.0 Blue/Green with `provider: kubernetes`, Deployment targets | Canary (traffic-shifting) analysis, service meshes, Argo Rollouts |
| Namespaces with zero or more plain `ResourceQuota` objects, including overlapping ones | `ClusterResourceQuota` (OpenShift), quotas shared across namespaces |
| Direct `ReleaseRequest` submission (advisory) | Native StatefulSet rollout management |
| API-level storage conflict detection | Driver-level attach behaviour, application data compatibility |
| Quota capacity | Physical node capacity: an approval does not mean the pods will schedule |

## Known limitations

The full register is in [KNOWN_ISSUES.md](KNOWN_ISSUES.md). The most important:

- **Reservations are logical.** They hold no Kubernetes quota; unmanaged workloads can still consume the capacity a release was approved for.
- **A revision pushed mid-rollout is not gated again by Flagger.** One that does not fit can partly start and use up quota until the Deployment's progress deadline.
- **The gate has no authentication and no NetworkPolicy** in this release. It is served only inside the cluster.
- **Single replica; high availability is not verified.**

## Documentation

| | |
|---|---|
| [docs/index.md](docs/index.md) | documentation map |
| [docs/quickstart.md](docs/quickstart.md) | build, install, demonstration, cleanup |
| [docs/architecture.md](docs/architecture.md) | formulas, lifecycle, ledger protocol, decisions, risks |
| [docs/engineering-overview.md](docs/engineering-overview.md) | design walkthrough for technical reviewers |
| [docs/benchmarks.md](docs/benchmarks.md) · [docs/test-results.md](docs/test-results.md) | measured evidence |
| [docs/threat-model.md](docs/threat-model.md) · [SECURITY.md](SECURITY.md) | security model and reporting |
| [KNOWN_ISSUES.md](KNOWN_ISSUES.md) · [issues](https://github.com/arikle-mishmipa/capacityops/issues) | known limitations and open work |
| [CHANGELOG.md](CHANGELOG.md) · [ROADMAP.md](ROADMAP.md) | release history and plans |

## Ownership

CapacityOps is designed, directed and maintained by Arik Lerner, with AI-assisted implementation. Copyright © 2026 Arik Lerner. The source is publicly visible, but **no open-source licence has been granted**: see [NOTICE.md](NOTICE.md). Third-party components keep their own licences: see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). Questions: [SUPPORT.md](SUPPORT.md).
