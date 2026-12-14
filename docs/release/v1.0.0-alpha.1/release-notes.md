# CapacityOps v1.0.0-alpha.1 | First Public Technical Preview

> **Experimental. For isolated technical evaluation only: do not install this release in production, or in a shared or untrusted cluster.**
>
> - The gate is **not authenticated**.
> - No gate **NetworkPolicy** is included.
> - There is **no mid-rollout revision locking**.
> - Reservations are **logical**; they are not enforced Kubernetes quota reservations.
> - **Unmanaged workloads can consume reserved capacity.**
> - Persistent storage validation does **not** guarantee application-level data integrity.
>
> There is no support commitment, and the `v1alpha1` APIs may change incompatibly in later releases.

## Overview

CapacityOps is a Kubernetes operator that holds back a managed Blue/Green release when the namespace `ResourceQuota` cannot hold both the release and the headroom production needs to scale. It integrates with Flagger 1.45.0 through its `confirm-rollout`, `confirm-promotion` and `rollback` webhooks, and keeps a durable, concurrency-safe ledger of reservations so that releases are never approved against the same capacity.

## Problem addressed

When Flagger scales up a Blue/Green release in a namespace with a tight quota, the new copy can take the quota that production's HPA needs. Quota admission then refuses production pods under load. Neither `ResourceQuota` nor Flagger nor PriorityClass and Cluster Autoscaler prevents this on its own: quota refuses pods one by one at creation, Flagger does not know about quota, and nodes and preemption act after admission.

## What is included

- Capacity engine that charges pods as quota admission does (init containers, sidecars, pod overhead, LimitRange defaults, CPU, memory, ephemeral storage, pod count, requests and limits), evaluates every overlapping quota, and plans Green, promotion, rollback and cleanup demand. Fails closed (`Unknown`, `Unsupported`).
- Production HPA headroom policies: `NextScaleUp` (default), `MaxReplicas`, `FixedReplicas`, `Percentage`.
- Durable reservation ledger with `resourceVersion` compare-and-swap; FIFO queue; automatic re-evaluation; approval expiry; supersession; crash recovery.
- Flagger Blue/Green gate and lifecycle tracking.
- Read-only persistent storage conflict detection (API-level).
- Audit (default) and enforce modes; status conditions, Events, printer columns, structured logs.
- Two CRDs: `CapacityPolicy`, `ReleaseRequest` (`capacity.capacityops.io/v1alpha1`).

Not included: Helm chart, published container images, admission-level revision locking, gate authentication and NetworkPolicy, break-glass grants, verified high availability, metrics contract. These are on the [roadmap](../../../ROADMAP.md); some exist on an unmerged development branch and are not part of this release.

## Measured result

Production HPA under real load on Kind, Flagger 1.45.0 alone versus with CapacityOps. One trial per case; CI run [49328449886](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328449886), tested commit `1a05eca93172c0822dde1759c9351ffb8cb7d214`:

| | Flagger alone | With CapacityOps |
|---|---|---|
| Production replicas available (HPA wanted 5) | 3 | 5 |
| Seconds below the desired count | 115 | 5 |
| Pod creations refused by quota | 16 | 0 |
| HTTP errors | 0 | 0 |

In this scenario, time below the desired replica count fell by about 95.7% and quota refusals by 100%. No effect on HTTP errors or availability is claimed. The cost is release delay.

Historical evidence, a separate run on `d512ee1` (same operator code, older dependencies; CI run 49137342338): 3 versus 5 replicas, 120 s versus 5 s (about 95.8%), 16 versus 0 refusals, zero errors in 299,904 and 298,751 requests. Those request totals are corrected: the run's own summary had dropped one load segment per case. Method and limits of both: [docs/benchmarks.md](../../benchmarks.md).

## Supported environments

Tested: Kubernetes 1.34.0 (Kind) and a 1.37.0 API server (envtest); Flagger 1.45.0 Blue/Green with `provider: kubernetes`. Everything else is untested ([docs/compatibility.md](../../compatibility.md)).

## Installation

From source only, on a disposable cluster: build the image, load it into a disposable Kind cluster and apply the Kustomize manifests ([docs/quickstart.md](../../quickstart.md)). No image is published and there is no Helm chart.

## Security model

Least-privilege RBAC: read-only on everything it evaluates, writes only to its own CRDs and Events, no cluster-admin. Non-root distroless image. Authorization comes only from the ledger, never from a status field. **The in-cluster gate has no caller authentication or NetworkPolicy in this release** ([KNOWN_ISSUES KI-4](../../../KNOWN_ISSUES.md)). Threat model: [docs/threat-model.md](../../threat-model.md). Report vulnerabilities privately ([SECURITY.md](../../../SECURITY.md)).

## Security fixes in this release

Go 1.27.5 and patched `golang.org/x/net`, `google.golang.org/grpc`, `golang.org/x/text` and OpenTelemetry modules remove 14 vulnerabilities `govulncheck` found reachable in the baseline. The compiled operator now has none reported as affecting its code ([docs/test-results.md](../../test-results.md) §3).

## Known issues

Read [KNOWN_ISSUES.md](../../../KNOWN_ISSUES.md) before evaluating. Most important:
- reservations are logical; unmanaged workloads can consume reserved capacity (KI-1, KI-2);
- a revision pushed mid-rollout that does not fit can partly start and hold quota until the Deployment's progress deadline (KI-3);
- no gate authentication or NetworkPolicy (KI-4);
- single replica, HA not verified (KI-8); installation from source only (KI-9).

## Breaking changes

None; this is the first release. The `v1alpha1` API may change in later pre-releases.

## Upgrade and rollback

There is no earlier release to upgrade from. To remove CapacityOps, delete the `CapacityPolicy` objects first (their finalizer is removed by the running operator), remove the gate webhooks from Canaries, then delete the installed manifests ([docs/quickstart.md](../../quickstart.md#cleanup)). Running workloads are not affected.

## Ownership

Copyright © 2026 Arik Lerner. **No open-source licence is granted**; the source is publicly visible for review. Third-party components keep their own licences ([NOTICE.md](../../../NOTICE.md), [THIRD_PARTY_NOTICES.md](../../../THIRD_PARTY_NOTICES.md)).

## Links

[Architecture](../../architecture.md) · [Engineering overview](../../engineering-overview.md) · [Test results and CI evidence](../../test-results.md) · [Quick start](../../quickstart.md) · [Known issues](../../../KNOWN_ISSUES.md) · [Changelog](../../../CHANGELOG.md)
