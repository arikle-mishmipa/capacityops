# Roadmap

This roadmap lists intended releases and their exit criteria. **It sets no dates**, and nothing beyond v1.0.0-alpha.1 is released. Items marked *under development* have an implementation on an unmerged branch; they are not part of any release until reviewed, merged and verified against the release commit.

| Release | Theme | Status |
|---|---|---|
| v1.0.0-alpha.1 | First public technical preview: capacity engine, reservation ledger, Flagger Blue/Green gate, storage preflight | [published 2026-12-14](https://github.com/arikle-mishmipa/capacityops/releases/tag/v1.0.0-alpha.1) (pre-release) |
| v1.0.0-alpha.2 | Safety and reliability stabilization | planned |
| v1.0.0-beta.1 | Observability and comprehensive regression | planned |
| v1.0.0-rc.1 | Realistic platform and cloud validation | planned |
| v1.0.0 | Stable release after explicit production-readiness criteria are met | planned |

Open work is tracked in [issues](https://github.com/arikle-mishmipa/capacityops/issues), grouped by [milestone](https://github.com/arikle-mishmipa/capacityops/milestones).

## v1.0.0-alpha.2: safety and reliability stabilization

| Item | Addresses | Status |
|---|---|---|
| Admission-level revision lock: refuse a new pod template while the approved revision holds a reservation | KI-3 (R5, R30) | under development (D37) |
| Gate NetworkPolicy and caller verification against live Flagger pods | KI-4 (R23) | under development (D39) |
| Authorized, scoped, expiring break-glass grants | recovery while the lock holds | under development (D40) |
| Audit-mode lifecycle: terminal phases for Flagger requests | KI-20 | under development (D38) |
| Two replicas with leader election, PodDisruptionBudget; HA tested on Kind | KI-8 | under development |
| Helm chart; multi-architecture image (amd64, arm64) with SBOM and vulnerability scan | KI-9 | under development |
| Retest KI-17 against the released code | KI-17 | planned |

Exit criteria: each item verified on Kind in GitHub Actions against the release commit; no open High-severity confirmed defect without a documented mitigation; fixable High or Critical vulnerabilities resolved.

## v1.0.0-beta.1: observability and comprehensive regression

- Prometheus-compatible metrics with a bounded-cardinality contract (decisions, reasons, queue length, reserved quantities, gate latency, conflicts); no labels with release IDs or commit hashes. No dashboards are shipped.
- End-to-end automation of the T01–T25 regression matrix on Kind where Kind can show it.
- Published, signed images and provenance, subject to the owner's approval. **Requirement before any image is distributed:** the image contains `NOTICE.md` and `THIRD_PARTY_NOTICES.md` (today's Dockerfile does not copy them).

## v1.0.0-rc.1: realistic platform and cloud validation

- GKE validation with Cluster Autoscaler, separating node scale-out from quota refusal (paid infrastructure needs the owner's approval first).
- Upgrade and rollback testing across releases; CRD versioning plan.

## v1.0.0

Production-readiness criteria will be written and agreed before this release: support policy, upgrade guarantees, security review, documented operational limits.

## Later (not scheduled)

- Physical capacity awareness: node capacity, affinity, taints, topology, Cluster Autoscaler limits.
- OpenShift: `ClusterResourceQuota`, quotas shared across namespaces, SCC compatibility.
- Storage protection: application compatibility policies, VolumeAttachment and topology checks, native StatefulSet support.
- Other release controllers (Argo Rollouts, plain Deployments with admission gating).

Out of scope: AI features, dashboards, a custom scheduler, automatic quota changes, pod eviction.
