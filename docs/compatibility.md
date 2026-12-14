# Compatibility: v1.0.0-alpha.1

"Tested" means CapacityOps was run against that version and the results are recorded in [test-results.md](test-results.md). Everything else is **untested**: it may work, but no claim is made.

## Kubernetes

| Version | How it was tested | Status |
|---|---|---|
| 1.34.0 | Kind v0.30.0 (`kindest/node:v1.34.0`, pinned by digest), GitHub-hosted runner: Flagger gate scenarios and the production HPA experiment | tested |
| 1.37.0 | envtest: real kube-apiserver and etcd binaries, no controllers or scheduler; CRD validation, quota-admission parity, ledger concurrency, gate and storage specs | tested at API-server level |
| other versions | — | untested |

The operator is built with Kubernetes client libraries v0.37.0 and controller-runtime v0.25.0. It reads `autoscaling/v2` HPAs, `apps/v1` Deployments and ReplicaSets and core objects, and installs its CRDs with `apiextensions.k8s.io/v1`. Native sidecars (restartable init containers) are charged as quota admission charges them; they need a Kubernetes version that supports them.

**Platforms:** only upstream Kubernetes on Kind has been tested. GKE, EKS, AKS and OpenShift are untested. OpenShift `ClusterResourceQuota` is not supported ([KNOWN_ISSUES KI-18](../KNOWN_ISSUES.md#ki-18-unsupported-platforms-and-workloads)).

## Flagger

| Version | Configuration | Status |
|---|---|---|
| 1.45.0 (chart 1.45.0) | Blue/Green, `provider: kubernetes` (`meshProvider=kubernetes`), no Prometheus, Deployment targets, optional HPA via `autoscalerRef` | tested |
| other versions | — | untested; Flagger behaviour CapacityOps relies on was verified in the 1.45.0 source and on Kind ([KNOWN_ISSUES KI-16](../KNOWN_ISSUES.md#ki-16-flagger-coupling)) |
| Canary (traffic-shifting) analysis, service-mesh providers | — | not supported |

Without Flagger, CapacityOps runs normally and accepts directly submitted `ReleaseRequest`s (tested in envtest without the Canary CRD).

## Workloads and quota

| Feature | Status |
|---|---|
| Deployments as Flagger targets | supported |
| StatefulSet rollouts | not supported (StatefulSet pods are seen by the storage preflight) |
| Plain `ResourceQuota`, several per namespace, overlapping | supported |
| Quota scopes `Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass`, `CrossNamespacePodAffinity` | evaluated (D16); any other scope gives `Unsupported`, never ignored |
| LimitRange defaults, RuntimeClass pod overhead, init and sidecar containers, ephemeral storage, extended resources | charged as quota admission charges them |
| Pod-level resources, DRA resource claims | `Unsupported` (blocks in enforce mode) |
| Mutating admission webhooks that change pod resources | not visible to the engine |

## Build and runtime

| Item | Version |
|---|---|
| Go toolchain | 1.27.5 (`toolchain` in `go.mod`; `go 1.26.0` minimum language version) |
| Container base images | `golang:1.27.5` (build stage) and `gcr.io/distroless/static:nonroot` (runtime), both pinned by digest |
| Architectures | the image builds for the host architecture by default (`docker build`). This release publishes no images; multi-architecture builds and runtime checks are unreleased work |

## Reporting compatibility results

Use the **Compatibility report** issue template. Include the Kubernetes distribution and version, Flagger version and provider, what you ran, and the `ReleaseRequest` status output.
