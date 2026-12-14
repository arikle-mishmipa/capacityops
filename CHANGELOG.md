# Changelog

All notable changes to CapacityOps are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow [Semantic Versioning](https://semver.org/) with pre-release labels.

## [Unreleased]

Nothing yet.

## [1.0.0-alpha.1] - pre-release

Published only when the GitHub release for tag `v1.0.0-alpha.1` exists on the [Releases page](https://github.com/arikle-mishmipa/capacityops/releases); until then this version is a release candidate.

**First Public Technical Preview.** Experimental; not recommended for production use. Contains the capabilities developed in roadmap phases A–D. See [KNOWN_ISSUES.md](KNOWN_ISSUES.md) before evaluating.

### Added
- A corrected HPA experiment report: it silently dropped load segments whose JSON a log message had split. The published request totals were recomputed from the raw logs.
- A release validation workflow: documentation and configuration checks, vulnerability scans of the source and the built binary, and the quick start executed as written on a GitHub-hosted runner.
- `CapacityPolicy` (cluster-scoped) and `ReleaseRequest` (namespaced) CRDs, API version `capacity.capacityops.io/v1alpha1`, with schema validation, defaults, conditions and printer columns.
- Pure, deterministic capacity engine (`internal/capacity`): per-pod quota charge including init containers, sidecars, pod overhead and LimitRange defaults; CPU, memory, ephemeral storage, pod count, requests and limits; every overlapping `ResourceQuota` evaluated separately; quota scopes; Green, promotion, rollback and cleanup stages; fail-closed `Unknown` and `Unsupported` outcomes. Compared with the real kube-apiserver quota admission chain in envtest.
- Production HPA headroom policies: `NextScaleUp` (default), `MaxReplicas`, `FixedReplicas`, `Percentage`.
- Deterministic release identity derived from the target's canonical workload specification.
- Durable reservation ledger in `CapacityPolicy.status`, written only by `resourceVersion` compare-and-swap; FIFO queue per namespace; approval expiry; queue timeout; supersession; crash recovery.
- Flagger 1.45.0 integration: `confirm-rollout`, `confirm-promotion` and `rollback` webhooks served in-cluster; Canary lifecycle tracking through promotion, failure and supersession; reservation release after cleanup.
- Read-only persistent storage preflight: conflicts between a release's pods and running pods (StatefulSet pods included) on RWO, RWOP and RWX volumes, by volume identity.
- Audit mode (default; never blocks) and enforce mode.
- Kind lab and Flagger experiments (`lab/kind`), Kind scenarios and the production HPA experiment in GitHub Actions (`tests/kind`).
- Release documentation: quick start, benchmarks, test results, known issues, threat model, engineering overview, notices.

### Security
- Go toolchain 1.27.4 → 1.27.5 and patched `golang.org/x/net`, `google.golang.org/grpc`, `golang.org/x/text` and OpenTelemetry modules, removing 14 vulnerabilities that `govulncheck` reported as reachable from the source (including one rated Critical and several High). Dockerfile base images pinned by digest. Details: [docs/test-results.md](docs/test-results.md) §3.

### Known issues
- See [KNOWN_ISSUES.md](KNOWN_ISSUES.md), in particular: reservations are logical (KI-1, KI-2); a mid-rollout revision that does not fit can partly start (KI-3); the gate has no caller authentication or NetworkPolicy (KI-4); installation from source only (KI-9).

### Not included
- Helm chart, published container images, admission-level revision locking, gate authentication and NetworkPolicy, break-glass grants, verified high availability. These are under development and unreleased.
