# CapacityOps project status

Last updated: 2026-12-09 · Current phase: **Phase 0 complete; awaiting approval for Phase 1**

## Phases

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + reproduce Flagger quota problem (Experiment A) | ⏳ Not started |
| 2 | Operator, CRDs, capacity engine | ⏳ |
| 3 | Flagger integration, queue, logical reservations | ⏳ |
| 4 | Security, recovery, automated acceptance tests | ⏳ |
| 5 | Helm chart, Docker image, GitHub Actions | ⏳ |
| 6 | Local validation, Experiments B/C, measured results | ⏳ |
| 7 | Terraform + GKE validation (requires approval and costs) | ⏳ |
| 8 | Final docs and published artifacts | ⏳ |

## Phase 0: what was done
- Inspected the environment: macOS arm64, 16 GB RAM, Docker Desktop 28.4 (8 GB, 10 CPU, buildx with amd64+arm64), kind 0.30, helm 4.3.2, kubectl 1.34.1, terraform 1.17.2, gcloud, gh 2.106.
- Installed Go 1.27.4, Kubebuilder 4.16.0 and golangci-lint 2.15.0 with Homebrew.
- GitHub: `gh` is authenticated as `arikle-mishmipa` (scopes: repo, workflow, read:org, gist). The repo did not exist and was created as a public repo. The token lacks `write:packages`, so GHCR publishing will use the Actions `GITHUB_TOKEN` (Phase 5).
- Scaffolded Kubebuilder go/v4 with domain `capacityops.io`. The group is `capacity.capacityops.io`, version `v1alpha1`.
- Defined the CRD contract: `CapacityPolicy` (cluster-scoped, short name `cpol`) and `ReleaseRequest` (namespaced, short name `rr`). This covers modes, defaults, enums, printer columns, immutability rule, and status fields for required, available, headroom, surge and reservation, plus conditions.
- Verified the Flagger v1.45.0 confirm-rollout semantics from docs and source. See docs/architecture.md §3.
- Wrote docs/architecture.md: components, formulas, lifecycle, concurrency and decisions D1–D7.
- Restructured the scaffold to the required layout (`test/` → `tests/`). Removed the devcontainer, AGENTS.md, the unpinned e2e workflow and the Apache license headers.

## Test results (actually executed)

| Date | Command | Result |
|---|---|---|
| 2026-12-09 | `make manifests generate fmt vet build` | ✅ pass |
| 2026-12-09 | `make test` (envtest, k8s 1.37 API server) | ✅ 7/7 specs pass (scaffold reconcile, CapacityPolicy defaults, nested defaults, invalid mode rejected, RR required fields, RR defaults and revision immutability, config/samples accepted by the CRDs) |
| 2026-12-09 | `make lint` (golangci-lint v2.15.0 + logcheck) | ✅ 0 issues |
| 2026-12-09 | GitHub Actions on a63cd18: Lint (run 48175311714), Tests (run 48175311618) | ✅ both success |

Mandatory acceptance tests 1–21: **none executed yet** (they belong to Phases 2–6).

## Defects found and fixed in Phase 0
- A non-pointer `metav1.Duration` defeated CRD defaults because it serialized as `"0s"`. Changed it to a pointer and added `default={}` on nested structs. A test now covers this.
- The scaffold's golangci-lint v2.13.1 failed under Go 1.27 (export data v5). Bumped it to v2.15.0.

## Open risks and unknowns
1. Green replica count after Flagger `ScaleFromZero` is not verified. To be measured in Phase 1.
2. When `status.lastAppliedSpec` (and therefore `checksum`) changes relative to the first confirm-rollout call. To be measured in Phase 1.
3. Kind's default node image is k8s 1.34 while the client libs are v0.37 (envtest 1.37). This is a client-newer-than-server skew to watch in Phase 1.
4. Scoped ResourceQuotas are `Unsupported` in v1alpha1 (fail-closed). This may block users of PriorityClass-scoped quotas.
5. Mutating admission webhooks that change pod resources cannot be detected.
6. Flagger cannot get approval when CapacityOps is down, even in audit mode. This is by design (fail-closed gate). Bypass: remove the webhook.

## Architectural deviations from the brief
- None. Clarification: the brief's "Approval expiration" is implemented as `CapacityPolicy.spec.approvalTTL` plus `ReleaseRequest.status.approvalExpiresAt`.

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- (this commit) Phase 0: record CI results

## Next phase
Phase 1: Kind lab plus reproducing the Flagger quota problem (Experiment A). Recommended model: Sonnet 5.5 (mostly scripting and measurement); use Opus for Phases 2–3.
