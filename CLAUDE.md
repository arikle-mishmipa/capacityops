# CLAUDE.md: context for AI agents working on CapacityOps

Read this file, then [PROJECT_STATUS.md](PROJECT_STATUS.md) (current phase, results, next step) and [docs/architecture.md](docs/architecture.md) (formulas, lifecycle, Flagger contract, decisions D1–D7). Do not repeat research recorded there.

## Working rules (from the project brief)
- Execute **one approved phase at a time**, then STOP and report. Phases are listed in PROJECT_STATUS.md.
- At the end of each phase: run all relevant tests, update PROJECT_STATUS.md and docs, then commit and push.
- Never claim a test passed unless it was executed. Record the actual commands and results.
- Get approval before paid cloud resources (GKE), unrelated resources, or privilege changes.
- No license file. No secrets, kubeconfigs, Terraform state or tfvars in git.
- Out of scope: AI, Grafana, Prometheus install, Istio, Argo Rollouts, Karpenter, Kueue, quota auto-modification, cloud quota APIs, custom scheduler, eviction.

## Environment safety (IMPORTANT)
- The workstation kubeconfig contains **corporate and production GKE contexts**, and the *current* context is a GKE lab. **Always** pass `--context kind-capacityops` (kubectl) or `--kube-context kind-capacityops` (helm). Never rely on the current context, and never run `kubectl config use-context`.
- Unrelated Kind clusters exist (`kind`, `flux-demo`). Do not delete or modify them. The lab cluster name is `capacityops`.
- Global git identity belongs to a different account. This repo uses a **repo-local** identity: `arikle-mishmipa <353829476+arikle-mishmipa@users.noreply.github.com>`. `gh` has two accounts; `arikle-mishmipa` must be active (`gh auth status`).
- Mac arm64, 16 GB RAM, Docker Desktop with 8 GB and 10 CPUs. Keep Kind to one node and stop the lab cluster when it is idle.

## Toolchain (pinned)
| Tool | Version | Notes |
|---|---|---|
| Go | 1.27.4 (`toolchain` in go.mod; `go 1.26.0` minimum) | brew |
| Kubebuilder | 4.16.0 | layout go/v4 |
| controller-runtime | v0.25.0 | k8s libs v0.37.0 |
| controller-tools | v0.22.0 | `make manifests generate` |
| golangci-lint | v2.15.0 (Makefile + .custom-gcl.yml) | v2.13.1 cannot read Go 1.27 export data |
| kind | v0.30.0 | |
| helm | v4.3.2 | |
| kubectl | v1.34.1 | |
| terraform | v1.17.2 | |
| Flagger (target) | v1.45.0 (chart 1.45.0, `meshProvider=kubernetes`) | install separately, lab only |

## Layout
`api/v1alpha1` CRD types · `internal/capacity` pure calculation engine · `internal/reservation` serialized admission · `internal/controller` reconcilers · `internal/integrations/flagger` webhook adapter · `config/` kustomize (generated CRDs/RBAC) · `charts/capacityops` Helm · `lab/kind`, `lab/gke` · `tests/` e2e/integration · `docs/`.

## Commands
- `make manifests generate` after any change to `api/` or to RBAC markers.
- `make test` runs unit tests and envtest (downloads k8s 1.37 test binaries into `bin/`).
- `make lint` runs the custom golangci-lint with the logcheck plugin.
- `make build` builds `bin/manager`.

## Conventions
- Kubebuilder markers drive CRDs. Keep optional durations as `*metav1.Duration`, and nested defaulted structs with `+kubebuilder:default={}`. Otherwise server-side defaults never apply (this bug was caught by a test in Phase 0).
- `internal/capacity` stays pure: no client calls. Unit test it table-driven.
- Decision code must fail closed: on any doubt return `Unknown`/`Unsupported`, never `Fits`.
- Commit messages are imperative and scoped (e.g. `capacity: add sidecar-aware pod demand`).
