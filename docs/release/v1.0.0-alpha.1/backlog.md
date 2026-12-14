# Proposed issue backlog, labels and milestones

**Status: proposal for the owner's review. Nothing here has been created on GitHub.** The repository has no issues and no milestones yet, and only GitHub's default labels, so none of the issues below duplicate existing ones. After review, create them with the commands in [publication.md](publication.md).

Every issue keeps the project's existing identifiers (risk `R…`, decision `D…`, known issue `KI-…`) in its body so evidence stays traceable.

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

| # | Title | Labels | Milestone |
|---|---|---|---|
| 1 | Refuse a new pod template while an approved release holds its reservation (KI-3, R5, R30) | bug, priority/P1, area/admission, area/flagger | v1.0.0-alpha.2 |
| 2 | Restrict and verify callers of the Flagger gate (KI-4, R23) | security, priority/P1, area/flagger | v1.0.0-alpha.2 |
| 3 | Helm chart for installation, upgrade and uninstall (KI-9) | enhancement, priority/P1, area/helm | v1.0.0-alpha.2 |
| 4 | Two replicas with leader election and PDB, HA verified on Kind (KI-8) | enhancement, priority/P1, area/reservation | v1.0.0-alpha.2 |
| 5 | Multi-architecture image build with SBOM and vulnerability scan in CI (KI-9) | enhancement, priority/P1, area/ci | v1.0.0-alpha.2 |
| 6 | Retest the development-branch gate defects against the released code (KI-17) | bug, priority/P2, area/flagger, area/reservation | v1.0.0-alpha.2 |
| 7 | Audit-mode Flagger requests stay `Approved` after the rollout (KI-20) | bug, priority/P3, area/flagger | v1.0.0-alpha.2 |
| 8 | Request refused mid-rollout stays `Queued` until `queueTimeout` (KI-21) | bug, priority/P3, area/reservation | v1.0.0-alpha.2 |
| 9 | Scoped, expiring break-glass for releases under a lock | enhancement, priority/P2, area/admission | v1.0.0-alpha.2 |
| 10 | Run the Kind e2e workflow on `main` and on release tags | enhancement, priority/P2, area/ci | v1.0.0-alpha.2 |
| 11 | Track GO-2026-6094 in `cel-go` (not reachable; pinned by Kubernetes libraries) | security, priority/P3, area/ci | v1.0.0-alpha.2 |
| 12 | Prometheus metrics with a bounded-cardinality contract | enhancement, priority/P2, area/observability | v1.0.0-beta.1 |
| 13 | Automate the T01–T25 regression matrix on Kind | enhancement, priority/P2, area/ci | v1.0.0-beta.1 |
| 14 | Publish signed images with provenance (needs owner approval) | enhancement, priority/P2, area/ci, security | v1.0.0-beta.1 |
| 15 | Namespace guard mode: limit unmanaged consumption of reserved capacity (KI-1, KI-2) | known-limitation, priority/P2, area/admission, area/reservation | v1.0.0-beta.1 |
| 16 | GKE validation with Cluster Autoscaler (paid infrastructure needs approval) | enhancement, priority/P2, compatibility | v1.0.0-rc.1 |
| 17 | Upgrade and rollback across releases; CRD versioning plan | enhancement, priority/P2, area/helm | v1.0.0-rc.1 |
| 18 | Physical node capacity awareness (KI-6) | known-limitation, priority/P3, area/capacity | — |
| 19 | OpenShift `ClusterResourceQuota` and cross-namespace reservations (KI-18) | enhancement, priority/P3, area/openshift | — |
| 20 | Storage: driver-level and topology checks (KI-5, R28) | known-limitation, priority/P3, area/storage | — |
| 21 | Ledger size and write contention at scale (R13) | performance, priority/P3, area/reservation | — |
| 22 | Mutating webhooks, pod-level resources and DRA claims are not modelled (KI-11, R11, R15) | known-limitation, priority/P3, area/capacity | — |

No P0 issue is proposed: no confirmed defect in this release lets CapacityOps break running production workloads, and the known High-severity limitations are documented with mitigations. The owner may decide otherwise for issues 1 and 2.

### Issue bodies

Each body follows the same structure. Full text for creation:

**1. Refuse a new pod template while an approved release holds its reservation**
> Known issue KI-3 (risks R5, R30; decision D36). Flagger calls `confirm-rollout` only when a rollout starts. A revision pushed mid-rollout that does not fit partly starts, and the admitted pods hold quota until the Deployment's progress deadline. Reproduced on Kind (Phase D scenario K06a). Proposed: an admission-level revision lock bound to workload identity, release identity and the ledger entry, confirmed before the gate answers 200 (D37, under development). Acceptance: on Kind, a V3 template written during V2's analysis is refused before any V3 pod exists; HPA scaling, scale subresource, status, promotion and rollback stay unaffected.

**2. Restrict and verify callers of the Flagger gate**
> Known issue KI-4 (risk R23). The gate is plain HTTP on a ClusterIP Service with no caller authentication and no NetworkPolicy. Proposed: a NetworkPolicy limiting ingress to Flagger, and caller verification against live Flagger pods (D39, under development). Acceptance: on Kind with an enforcing CNI, an unrelated pod cannot reach the gate, and a pod that can reach it but is not Flagger is refused.

**3. Helm chart**
> KI-9. Acceptance: fresh install, configuration change, upgrade, failed upgrade, rollback, uninstall and reinstall tested on Kind; CRD lifecycle and safe uninstall documented.

**4. HA verified on Kind**
> KI-8, R19. Acceptance: leader and non-leader failure, concurrent gate calls and rolling upgrade on Kind keep exactly one reservation per release; the compare-and-swap protocol stays the correctness mechanism.

**5. Multi-architecture image build**
> KI-9. Acceptance: linux/amd64 and linux/arm64 built from the release commit, SBOM generated, fixable High or Critical findings fail the build, and each architecture is started on a native runner.

**6. Retest development-branch gate defects**
> KI-17. Two defects fixed on the development branch involve gate calls for revisions Flagger has already promoted or abandoned. Acceptance: envtest or Kind tests show whether v1.0.0-alpha.1 behaves the same; fix or close accordingly.

**7. Audit-mode requests stay Approved** (KI-20) and **8. Refused mid-rollout request stays Queued** (KI-21): acceptance is the correct terminal phase in envtest and Kind.

**9. Break-glass**
> Authorized, scoped (workload or namespace), mandatory reason, expiring, audited; never a permanent bypass; does not discard active reservations (D40, under development).

**10. Kind e2e on main and tags**
> The workflow runs automatically only for a development branch push; releases rely on a manual dispatch. Acceptance: runs on pushes to `main` and on `v*` tags within the existing limits (GitHub-hosted, one Kind job at a time, 30 minutes per job).

**11. cel-go GO-2026-6094**
> Reported by `govulncheck` in an imported package; not called by CapacityOps. Fixed in cel-go v0.30.0, which the Kubernetes v0.37 libraries do not yet require. Close when the Kubernetes libraries move to a fixed version.

**12–22**: as titled; each cites the identifiers shown, with acceptance criteria from [ROADMAP.md](../../../ROADMAP.md) and [KNOWN_ISSUES.md](../../../KNOWN_ISSUES.md).
