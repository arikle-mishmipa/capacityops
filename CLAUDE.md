# CLAUDE.md: context for AI agents working on CapacityOps

Read this file, then [PROJECT_STATUS.md](PROJECT_STATUS.md) (current phase, results, next step) and [docs/architecture.md](docs/architecture.md) (formulas, lifecycle, Flagger contract, decisions D1–D20, risks). The roadmap is Phases A–G (see PROJECT_STATUS); the [architecture review](docs/reviews/architecture-review-2026-12.md) explains why. Measured Flagger behaviour is in [docs/experiments/phase1](docs/experiments/phase1/README.md); several Phase 0 assumptions were wrong, so trust the measurements. Do not repeat research recorded there.

## Working rules (from the project brief)
- Execute **one approved phase at a time**, then STOP and report. Phases are listed in PROJECT_STATUS.md.
- At the end of each phase: run all relevant tests, update PROJECT_STATUS.md and docs, then commit and push.
- Never claim a test passed unless it was executed. Record the actual commands and results.
- Get approval before paid cloud resources (GKE), unrelated resources, or privilege changes.
- No license file. No secrets, kubeconfigs, Terraform state or tfvars in git.
- Out of scope: AI, Grafana, Prometheus install, Istio, Argo Rollouts, Karpenter, Kueue, quota auto-modification, cloud quota APIs, custom scheduler, eviction.

## Environment safety (IMPORTANT)
- Treat the machine's default kubeconfig as off limits. Never read it, write it or change the current context.
- The lab uses its own kubeconfig, `lab/kind/out/kubeconfig`. **Every** kubectl and helm command must pass it and the context explicitly (`--context kind-capacityops` / `--kube-context kind-capacityops`). Use the `k()` / `h()` helpers in `lab/kind/lib.sh`.
- The Makefile exports `KUBECONFIG` to the lab kubeconfig for the same reason. Keep that line.
- Only the Kind cluster `capacityops` may be created, changed or deleted. Leave every other cluster alone.
- This repository is public: never commit context names, account details, credentials or infrastructure details. Workstation-specific notes belong in `CLAUDE.local.md` (git-ignored).
- Mac arm64, 16 GB RAM. Keep Kind to one node and stop or delete the lab cluster when it is idle.

## Toolchain (pinned)
| Tool | Version | Notes |
|---|---|---|
| Go | 1.27.5 (`toolchain` in go.mod, fetched by the go command; `go 1.26.0` minimum) | brew 1.27.4 + toolchain download |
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
(Lab: `lab/kind` holds the reproducible Flagger experiments, see its README.)

`api/v1alpha1` CRD types · `internal/capacity` pure calculation engine · `internal/reservation` ledger (CAS store, binding, snapshot, authorization) · `internal/controller` reconcilers · `internal/integrations/flagger` gate HTTP server and Canary reader · `internal/storage` pure storage preflight · `config/` kustomize (generated CRDs/RBAC) · `charts/capacityops` Helm · `lab/kind`, `lab/gke` · `tests/` e2e/integration (`tests/kind`: Phase D Flagger scenarios, GitHub Actions only) · `docs/`.

## Commands
- `make manifests generate` after any change to `api/` or to RBAC markers.
- `make test` runs the lab-guard tests, unit tests and envtest (downloads k8s 1.37 test binaries into `bin/`). envtest never attaches to an existing cluster (`USE_EXISTING_CLUSTER` is forced off).
- `make test-race` runs the same Go tests with the race detector.
- `make test-e2e` needs Kind and is refused unless it targets a dedicated `capacityops-test-e2e[-suffix]` cluster with its own kubeconfig (`tests/utils/safety.go`). Do not run it on the shared development machine; Kind tests belong in GitHub Actions (D19).
- `make lint` runs the custom golangci-lint with the logcheck plugin.
- `make build` builds `bin/manager`.
- `make chart-sync` copies the generated CRDs and ClusterRole into `charts/capacityops/files/` (run it after `make manifests`); `make chart-check` diffs them, runs `helm lint --strict` and renders the chart. `make test` depends on both `helm` and `chart-sync`.
- `make helm` installs the pinned helm v4.3.2 into `bin/`. The Bash safety check may refuse the Makefile's `go-install-tool` (it contains `rm -f`); then `GOBIN=<scratch> go install helm.sh/helm/v4/cmd/helm@v4.3.2` and link `bin/helm`.

## Conventions
- Kubebuilder markers drive CRDs. Keep optional durations as `*metav1.Duration`, and nested defaulted structs with `+kubebuilder:default={}`. Otherwise server-side defaults never apply (this bug was caught by a test in Phase 0).
- `internal/capacity` stays pure: no client calls, no clock, deterministic output. Unit test it table-driven. Any change to pod charging or quota fit must keep the envtest admission-parity suite (`internal/controller/quota_parity_test.go`) green; it compares the engine with the real kube-apiserver admission chain. Engine formulas are in architecture §5.
- Decision code must fail closed: on any doubt return `Unknown`/`Unsupported`, never `Fits`.
- Ledger rules (architecture §6, D12, D21–D28):
  - Every ledger write goes through `reservation.Store` (`Apply`, or `ApplyAll` for existing entries) with the policy's `resourceVersion`. Never use an unconditional patch on `CapacityPolicy.status`.
  - Decisions read through the uncached `APIReader`. The cache only triggers reconciles.
  - Only `reservation.Authorize` authorizes; ReleaseRequest status never does.
  - Active entries never expire; release only through `ReleaseSafe`.
  - Phase transitions must be legal in `legalTransitions` (`internal/controller/releaserequest_status.go`).
- Phase C envtest specs are named C01–C25 / AT* / T25 (`internal/controller/ledger_*_test.go`). Run them alone with `-ginkgo.focus "Phase C"`. Put `-timeout` and other `go test` flags **before** `-ginkgo.*` flags. Ginkgo refuses `go test -count>1`, so repeat runs with a shell loop. envtest has no quota controller: tests subtract usage after deleting pods, but pod creation is charged by the real admission plugin.
- Phase D specs (`internal/controller/flagger_*_test.go`) run with `-ginkgo.focus "Phase D"`. They install the vendored Flagger v1.45.0 Canary CRD from `internal/integrations/flagger/testdata/` (upstream sha256 in its header); the first spec (AT19) runs before it is installed. Re-vendor it on any Flagger upgrade.
- Flagger rules from the v1.45.0 source (do not re-research): every status write sets the Canary `lastTransitionTime`; every promotion creates a new primary ReplicaSet (random `flagger-id` annotation); the gate checksum is not the revision (identity comes from the live target template).
- The gate (`/gate/confirm-rollout|confirm-promotion|rollback`, port 8090) answers only from `reservation.Authorize`. `rollback` returns 200 only for a definite enforce-mode refusal; every error means "no rollback".
- Storage preflight results are `Safe`, `NotApplicable`, `Conflict`, `Unknown` or `Unsupported`; only the first two pass. Never compare storage by claim name: use `storage.IdentityOf`.
- Phase E specs (`internal/controller/phase_e_admission_test.go`) run with `-ginkgo.focus "Phase E"`. They render the chart's `rbac.yaml` and `admission.yaml` with the pinned helm (`HELM` env or `bin/helm`) and run the operator impersonated as its ServiceAccount, so the CEL and RBAC that ship are the ones tested.
- Admission policies (`charts/capacityops/templates/admission.yaml`, phase-e.md): guard every optional CEL field with `has()`. `request.subResource` and `request.dryRun` are absent when empty or false; an unguarded access errors and, with `failurePolicy: Fail`, denies every matching request. Never match scale, status or pods in a policy: production scaling and recovery must stay outside admission. Flagger only scales the target; the primary is never locked.
- The gate answers 200 at enforce-mode `confirm-rollout` only after the lock probe is refused with `capacityops-lock-confirmed` and the target re-read matches the approved identity (D37). Callers are verified by source IP against live pods (D39).
- Kind scenarios (`tests/kind/*.sh`) refuse to run outside GitHub-hosted runners. Never run them locally. Phase E: `.github/workflows/kind-e2e.yml` builds the multi-platform image once (artifact, never pushed), then chains `runtime` (amd64, arm64), `gate` (`run.sh`), `hpa`, `security`, `ha`, `helm` (`phase_e.sh`) and `flux`, one Kind job at a time, each at most 30 minutes. The operator is installed from the Helm chart (`install_capacityops` in `tests/kind/lib.sh`).
- Commit messages are imperative and scoped (e.g. `capacity: add sidecar-aware pod demand`).
