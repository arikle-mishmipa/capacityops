# Issue backlog, labels and milestones

**Created on GitHub on 2026-12-14** with `hack/publish_backlog.py`. GitHub is now the record: [issues](https://github.com/arikle-mishmipa/capacityops/issues) and [milestones](https://github.com/arikle-mishmipa/capacityops/milestones). This file keeps the text they were created from. Item `N` below is issue `#N+2`, because pull requests took `#1` and `#2`.

Every issue keeps the project's existing identifiers (risk `R…`, decision `D…`, known issue `KI-…`). No release dates are set.

**Categories:** confirmed defect: 3, known limitation: 7, future enhancement: 11, unverified risk: 1. Of all 22, 7 are already implemented on the unmerged branch `feature/phase-e`; those are **not** part of v1.0.0-alpha.1.

## Labels

GitHub's defaults `bug`, `enhancement` and `documentation` already exist and are kept. To be created:

| Label | Colour | Description |
|---|---|---|
| security | `b60205` | Security-relevant defect or hardening |
| performance | `fbca04` | Latency, API load, object size |
| known-limitation | `c5def5` | Documented limitation of the current design |
| compatibility | `bfdadc` | Results or support for other versions and platforms |
| priority/P0 | `b60205` | Blocks the next release or is an active security risk |
| priority/P1 | `d93f0b` | Required for the next planned release |
| priority/P2 | `fbca04` | Planned; should be in a near release |
| priority/P3 | `0e8a16` | Later or opportunistic |
| area/capacity | `1d76db` | Capacity engine and quota semantics |
| area/reservation | `1d76db` | Ledger, queue, lifecycle, recovery |
| area/admission | `1d76db` | Admission policies and enforcement |
| area/flagger | `1d76db` | Flagger gate and Canary lifecycle |
| area/storage | `1d76db` | Storage preflight |
| area/observability | `1d76db` | Metrics, events, logs |
| area/openshift | `1d76db` | OpenShift and shared quota |
| area/helm | `1d76db` | Helm chart and installation |
| area/ci | `1d76db` | CI, release engineering, supply chain |

The default labels `good first issue` and `help wanted` suggest outside code contributions, which are not accepted during the preview ([CONTRIBUTING.md](../../../CONTRIBUTING.md)). Consider deleting them.

## Milestones

No due dates are proposed.

| Milestone | Description |
|---|---|
| v1.0.0-alpha.2 | Safety and reliability stabilization |
| v1.0.0-beta.1 | Observability and comprehensive regression |
| v1.0.0-rc.1 | Realistic platform and cloud validation |
| v1.0.0 | Stable release after explicit production-readiness criteria |

## Issues

| # | Title | Category | On unmerged branch | Labels | Milestone |
|---|---|---|---|---|---|
| 1 | Refuse a new pod template while an approved release holds its reservation (KI-3, R5, R30) | Confirmed defect | yes | bug, priority/P1, area/admission, area/flagger | v1.0.0-alpha.2 |
| 2 | Restrict and verify callers of the Flagger gate (KI-4, R23) | Known limitation | yes | security, known-limitation, priority/P1, area/flagger | v1.0.0-alpha.2 |
| 3 | Helm chart for installation, upgrade and uninstall (KI-9) | Future enhancement | yes | enhancement, priority/P1, area/helm | v1.0.0-alpha.2 |
| 4 | Two replicas with leader election and PodDisruptionBudget, verified on Kind (KI-8, R19) | Future enhancement | yes | enhancement, priority/P1, area/reservation | v1.0.0-alpha.2 |
| 5 | Multi-architecture image build with SBOM and vulnerability scan in CI (KI-9) | Future enhancement | yes | enhancement, priority/P1, area/ci | v1.0.0-alpha.2 |
| 6 | Test whether two gate defects fixed on the development branch affect the released code (KI-17) | Unverified risk | fix, untested on release | known-limitation, priority/P2, area/flagger, area/reservation | v1.0.0-alpha.2 |
| 7 | Audit-mode Flagger requests stay `Approved` after the rollout (KI-20) | Confirmed defect | yes | bug, priority/P3, area/flagger | v1.0.0-alpha.2 |
| 8 | A request refused mid-rollout stays `Queued` until `queueTimeout` (KI-21) | Confirmed defect | no | bug, priority/P3, area/reservation | v1.0.0-alpha.2 |
| 9 | Authorized, scoped, expiring break-glass for releases under a revision lock | Future enhancement | yes | enhancement, priority/P2, area/admission | v1.0.0-alpha.2 |
| 10 | Run the Kind e2e workflow on `main` and on release tags | Future enhancement | no | enhancement, priority/P2, area/ci | v1.0.0-alpha.2 |
| 11 | Track GO-2026-6094 in `cel-go` (present, not called) | Known limitation | no | security, known-limitation, priority/P3, area/ci | v1.0.0-alpha.2 |
| 12 | Prometheus metrics with a bounded-cardinality contract | Future enhancement | no | enhancement, priority/P2, area/observability | v1.0.0-beta.1 |
| 13 | Automate the T01-T25 regression matrix on Kind | Future enhancement | no | enhancement, priority/P2, area/ci | v1.0.0-beta.1 |
| 14 | Publish signed images with provenance (needs owner approval) | Future enhancement | no | enhancement, priority/P2, area/ci, security | v1.0.0-beta.1 |
| 15 | Namespace guard mode: limit unmanaged consumption of reserved capacity (KI-1, KI-2) | Known limitation | no | known-limitation, priority/P2, area/admission, area/reservation | v1.0.0-beta.1 |
| 16 | GKE validation with Cluster Autoscaler (paid infrastructure needs approval) | Future enhancement | no | enhancement, priority/P2, compatibility | v1.0.0-rc.1 |
| 17 | Upgrade and rollback across releases; CRD versioning plan | Future enhancement | no | enhancement, priority/P2, area/helm | v1.0.0-rc.1 |
| 18 | Physical node capacity awareness (KI-6) | Known limitation | no | known-limitation, priority/P3, area/capacity | — |
| 19 | OpenShift `ClusterResourceQuota` and cross-namespace reservations (KI-18) | Future enhancement | no | enhancement, priority/P3, area/openshift | — |
| 20 | Storage: driver-level and topology checks (KI-5, R28) | Known limitation | no | known-limitation, priority/P3, area/storage | — |
| 21 | Ledger size and write contention at scale (KI-15, R13) | Known limitation | no | performance, known-limitation, priority/P3, area/reservation | — |
| 22 | Mutating webhooks, pod-level resources and DRA claims are not modelled (KI-11, R11, R15) | Known limitation | no | known-limitation, priority/P3, area/capacity | — |

No P0 issue is proposed: no confirmed defect in this release is known to let CapacityOps break running production workloads, and the High-severity limitations are documented with mitigations.

## Issue texts

### 1. Refuse a new pod template while an approved release holds its reservation (KI-3, R5, R30)

- Labels: bug, priority/P1, area/admission, area/flagger
- Milestone: v1.0.0-alpha.2

**Category:** Confirmed defect

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1. Verified there on Kind (D37).

Flagger calls `confirm-rollout` only when a rollout starts. A revision pushed mid-rollout that does not fit can partly start, and the admitted pods hold quota until the Deployment's progress deadline (decision D36; reproduced in Phase D Kind scenario K06a).

**Acceptance criteria:** On Kind, a new template written during an analysis is refused before any of its pods exist; HPA scaling, the scale subresource, status, promotion and rollback are unaffected.

### 2. Restrict and verify callers of the Flagger gate (KI-4, R23)

- Labels: security, known-limitation, priority/P1, area/flagger
- Milestone: v1.0.0-alpha.2

**Category:** Known limitation

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1. (D39)

The gate is plain HTTP on a ClusterIP Service with no caller authentication and no NetworkPolicy.

**Acceptance criteria:** On Kind with a CNI that enforces NetworkPolicy, an unrelated pod cannot reach the gate, and a caller that is not Flagger is refused.

### 3. Helm chart for installation, upgrade and uninstall (KI-9)

- Labels: enhancement, priority/P1, area/helm
- Milestone: v1.0.0-alpha.2

**Category:** Future enhancement

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1.

v1.0.0-alpha.1 installs from source with Kustomize only.

**Acceptance criteria:** Fresh install, configuration change, upgrade, failed upgrade, rollback, uninstall and reinstall tested on Kind; CRD lifecycle and safe uninstall documented.

### 4. Two replicas with leader election and PodDisruptionBudget, verified on Kind (KI-8, R19)

- Labels: enhancement, priority/P1, area/reservation
- Milestone: v1.0.0-alpha.2

**Category:** Future enhancement

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1.

v1.0.0-alpha.1 runs one replica; high availability is not verified.

**Acceptance criteria:** Leader and non-leader failure, concurrent gate calls and a rolling upgrade on Kind keep exactly one reservation per release; compare-and-swap stays the correctness mechanism.

### 5. Multi-architecture image build with SBOM and vulnerability scan in CI (KI-9)

- Labels: enhancement, priority/P1, area/ci
- Milestone: v1.0.0-alpha.2

**Category:** Future enhancement

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1. No image is published.

v1.0.0-alpha.1 has no multi-architecture build and publishes no image.

**Acceptance criteria:** linux/amd64 and linux/arm64 built from the release commit, SBOM generated, fixable High or Critical findings fail the build, each architecture started on a native runner. No image leaves CI, through a registry or a workflow artifact, without `NOTICE.md` and `THIRD_PARTY_NOTICES.md` inside it.

### 6. Test whether two gate defects fixed on the development branch affect the released code (KI-17)

- Labels: known-limitation, priority/P2, area/flagger, area/reservation
- Milestone: v1.0.0-alpha.2

**Category:** Unverified risk

**Status:** A fix exists on the unmerged branch `feature/phase-e`; whether v1.0.0-alpha.1 is affected has not been tested.

Both involve a gate request for a revision Flagger has already finished with, and on the development branch could leave an unneeded reservation until it expired.

**Acceptance criteria:** envtest or Kind tests show whether v1.0.0-alpha.1 behaves the same; fix or close accordingly.

### 7. Audit-mode Flagger requests stay `Approved` after the rollout (KI-20)

- Labels: bug, priority/P3, area/flagger
- Milestone: v1.0.0-alpha.2

**Category:** Confirmed defect

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1. (D38)

In audit mode a Flagger release's `ReleaseRequest` is not moved to a terminal phase when the rollout ends. Releases are not blocked, but the listed state is stale.

**Acceptance criteria:** Audit requests end `Completed`, `Failed` or `Superseded`, also after a restart, in envtest and on Kind.

### 8. A request refused mid-rollout stays `Queued` until `queueTimeout` (KI-21)

- Labels: bug, priority/P3, area/reservation
- Milestone: v1.0.0-alpha.2

**Category:** Confirmed defect

**Status:** Not implemented. Not checked on the development branch.

After Flagger aborts a mid-rollout revision that CapacityOps refused, that revision's request stays `Queued` although Flagger will not roll it out again unless the target changes.

**Acceptance criteria:** The request reaches the correct terminal phase promptly, in envtest and on Kind.

### 9. Authorized, scoped, expiring break-glass for releases under a revision lock

- Labels: enhancement, priority/P2, area/admission
- Milestone: v1.0.0-alpha.2

**Category:** Future enhancement

**Status:** Implemented on the unmerged branch `feature/phase-e`; not part of v1.0.0-alpha.1. (D40)

Needed once a revision lock exists: recovery must remain possible.

**Acceptance criteria:** Explicit authorization, workload or namespace scope, mandatory reason, expiry and audit evidence; no permanent bypass; active reservations are not discarded.

### 10. Run the Kind e2e workflow on `main` and on release tags

- Labels: enhancement, priority/P2, area/ci
- Milestone: v1.0.0-alpha.2

**Category:** Future enhancement

**Status:** Not implemented.

The Kind e2e workflow runs on a development branch push or by manual dispatch; releases rely on the dispatch.

**Acceptance criteria:** Runs on pushes to `main` and on `v*` tags within the existing limits (GitHub-hosted runners, one Kind job at a time, 30 minutes per job).

### 11. Track GO-2026-6094 in `cel-go` (present, not called)

- Labels: security, known-limitation, priority/P3, area/ci
- Milestone: v1.0.0-alpha.2

**Category:** Known limitation

**Status:** Not implemented.

`govulncheck` reports GO-2026-6094 (GHSA-gcjh-h69q-9w9g, Medium) in `github.com/google/cel-go` v0.29.2, linked through the Kubernetes API server libraries. CapacityOps does not call the affected functions. Fixed in v0.30.0.

**Acceptance criteria:** Closed when the Kubernetes library update in use requires a fixed `cel-go` version.

### 12. Prometheus metrics with a bounded-cardinality contract

- Labels: enhancement, priority/P2, area/observability
- Milestone: v1.0.0-beta.1

**Category:** Future enhancement

**Status:** Not implemented.

Observability is status conditions, Events, printer columns and logs.

**Acceptance criteria:** Decisions, reasons, queue length, reserved quantities, gate latency and conflicts are exposed; no label carries a release ID or commit hash.

### 13. Automate the T01-T25 regression matrix on Kind

- Labels: enhancement, priority/P2, area/ci
- Milestone: v1.0.0-beta.1

**Category:** Future enhancement

**Status:** Not implemented.

Several scenarios of the matrix are covered only in unit tests or envtest, and some not at all (see docs/test-results.md).

**Acceptance criteria:** Every scenario Kind can show runs in CI against the release commit; the rest are listed with the reason.

### 14. Publish signed images with provenance (needs owner approval)

- Labels: enhancement, priority/P2, area/ci, security
- Milestone: v1.0.0-beta.1

**Category:** Future enhancement

**Status:** Not implemented.

No image is published or signed.

**Acceptance criteria:** Signed multi-architecture images with provenance. Each image contains `NOTICE.md` and `THIRD_PARTY_NOTICES.md`.

### 15. Namespace guard mode: limit unmanaged consumption of reserved capacity (KI-1, KI-2)

- Labels: known-limitation, priority/P2, area/admission, area/reservation
- Milestone: v1.0.0-beta.1

**Category:** Known limitation

**Status:** Not implemented.

Reservations are logical: they hold no Kubernetes quota, and workloads outside CapacityOps consume it normally.

**Acceptance criteria:** A design with its guarantees stated, tested for concurrent admission, that does not block production HPA scaling or recovery.

### 16. GKE validation with Cluster Autoscaler (paid infrastructure needs approval)

- Labels: enhancement, priority/P2, compatibility
- Milestone: v1.0.0-rc.1

**Category:** Future enhancement

**Status:** Not implemented.

Evidence so far comes from one-node Kind clusters.

**Acceptance criteria:** Node scale-out demonstrated separately from quota refusal; cost approved in advance and the lab destroyed afterwards.

### 17. Upgrade and rollback across releases; CRD versioning plan

- Labels: enhancement, priority/P2, area/helm
- Milestone: v1.0.0-rc.1

**Category:** Future enhancement

**Status:** Not implemented. The development branch tests Helm upgrade and rollback of one chart version only.

There is one release, and the API is `v1alpha1`.

**Acceptance criteria:** Upgrade and rollback between consecutive releases tested with live reservations; a written CRD versioning and migration plan.

### 18. Physical node capacity awareness (KI-6)

- Labels: known-limitation, priority/P3, area/capacity
- Milestone: —

**Category:** Known limitation

**Status:** Not implemented.

Only namespace quota is modelled; an approval does not mean the pods will schedule.

**Acceptance criteria:** A decision states separately what is known about node capacity, without claiming guaranteed scheduling.

### 19. OpenShift `ClusterResourceQuota` and cross-namespace reservations (KI-18)

- Labels: enhancement, priority/P3, area/openshift
- Milestone: —

**Category:** Future enhancement

**Status:** Not implemented.

Only namespace `ResourceQuota` is supported; a compare-and-swap on one policy is not a transaction across several.

**Acceptance criteria:** Shared quota domains are reserved atomically, verified on OpenShift.

### 20. Storage: driver-level and topology checks (KI-5, R28)

- Labels: known-limitation, priority/P3, area/storage
- Milestone: —

**Category:** Known limitation

**Status:** Not implemented.

The storage preflight compares API-level volume identity and access modes only; it does not verify CSI attach behaviour or topology.

**Acceptance criteria:** Documented checks for attachment and topology, tested against a real CSI driver.

### 21. Ledger size and write contention at scale (KI-15, R13)

- Labels: performance, known-limitation, priority/P3, area/reservation
- Milestone: —

**Category:** Known limitation

**Status:** Not implemented.

One `CapacityPolicy` holds at most 256 entries and every write rewrites the object.

**Acceptance criteria:** Measured limits on a real cluster and, if needed, a design that keeps the compare-and-swap guarantee.

### 22. Mutating webhooks, pod-level resources and DRA claims are not modelled (KI-11, R11, R15)

- Labels: known-limitation, priority/P3, area/capacity
- Milestone: —

**Category:** Known limitation

**Status:** Not implemented.

Mutating admission webhooks that change pod resources are invisible to the engine; pod-level resources and DRA claims give `Unsupported`.

**Acceptance criteria:** Each input is either modelled and compared with real admission, or stays explicitly `Unsupported`.
