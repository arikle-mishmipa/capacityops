# Test results: v1.0.0-alpha.1

Every result below was executed; each states where and on which code. "envtest" means a real kube-apiserver 1.37.0 and etcd running locally with no controllers or scheduler; tests simulate the controller-manager where needed. "Kind" means a one-node Kind cluster (Kubernetes 1.34.0) on a GitHub-hosted runner with real Flagger 1.45.0, real controllers and real quota admission.

## 1. What was tested on which code

| Code | What it is | Evidence |
|---|---|---|
| `6633f85` | `main`: Phase D merged (the release baseline) | CI Tests and Lint passed (runs 49149744668, 49149744697) |
| `d512ee1` | Same operator code as `6633f85`; later commits changed documentation only | Kind run 49137342338: gate scenarios 44/44, HPA experiment 9/9 |
| `1a05eca` | Release candidate: `6633f85` plus security dependency updates (Go 1.27.5, patched modules; no operator code change) and release documentation | local regression (§2); vulnerability scans (§3); CI and Kind runs (§4) |

## 2. Local regression on the release candidate

Run on macOS arm64 with `USE_EXISTING_CLUSTER=false` and `KUBECONFIG=/dev/null` (tests can never reach a real cluster), Go 1.27.5, envtest 1.37.0.

| Check | Command | Result |
|---|---|---|
| Lab safety guard | `make test` → `test-lab` | PASS, 57 of 57 |
| Full suite | `make test` | PASS |
| Controller suite: CRD validation, 32 quota-admission parity cases, concurrency and recovery (C01–C25, T25), acceptance specs (AT*), Flagger gate and lifecycle, storage | `go test -count=1 -v ./internal/controller/` | PASS: 127 passed, 0 failed, 1 skipped (the ledger benchmark, which runs only with `CAPACITYOPS_BENCH=1`) |
| Capacity engine | `go test -count=1 -v ./internal/capacity/` | PASS: 31 tests, 169 subtests |
| Storage preflight | `go test -count=1 -v ./internal/storage/` | PASS: 5 tests, 30 subtests |
| Reservation ledger | `go test -count=1 -v ./internal/reservation/` | PASS: 9 tests, 18 subtests |
| Flagger gate | `go test -count=1 -v ./internal/integrations/flagger/` | PASS: 5 tests, 6 subtests |
| Test-safety utilities | `go test -count=1 -v ./tests/utils/` | PASS: 3 tests, 13 subtests |
| Race detector | `make test-race`, plus `go test -count=1 -race` for the two packages the test cache served | PASS, 0 data races |
| Lint | `make lint` (golangci-lint v2.15.0 with the logcheck plugin) | PASS, 0 issues; no rule relaxed |
| Build | `make build` | PASS |

Passing the race detector shows no data race in the executed paths. It does not prove distributed concurrency correctness; that rests on the compare-and-swap protocol and the C01–C25 and T25 envtest specs.

### Coverage (statement coverage, `make test`)

| Package | Coverage |
|---|---|
| `internal/capacity` (engine) | 96.3% |
| `internal/storage` | 84.6% |
| `internal/controller` | 83.2% |
| `internal/integrations/flagger` | 45.7% (the HTTP server and Canary reader are also exercised by envtest specs counted under `internal/controller`) |
| `tests/utils` | 28.5% |
| `internal/reservation` | 15.9% (the store is exercised mainly by the controller envtest specs) |

## 3. Vulnerability scans

Tool: `govulncheck` against the Go vulnerability database (vuln.go.dev), run outside the repository. The local runs below used v1.1.4; the release validation workflow uses v1.11.0, because v1.1.4 crashes on Linux with Go 1.27. `govulncheck` reports known vulnerabilities in Go code and distinguishes reachable code from dependency presence; finding nothing does not prove the software is free of vulnerabilities, and it does not scan container base images.

### Release baseline `6633f85` (before the update)

Source scan (`govulncheck ./...`): **14 vulnerabilities reachable from CapacityOps code**, in `golang.org/x/net` v0.57.0, `google.golang.org/grpc` v1.82.1, OpenTelemetry v1.44.0 modules and the Go 1.27.4 standard library, plus 9 in imported or required code that is not called. A container scan of the same dependency set on the development branch (grype, 2026-12-13) rated one of them Critical (GO-2026-6612) and several High.

| ID | Component (version → fixed) | Severity (grype) | Reachable | Exposure in CapacityOps |
|---|---|---|---|---|
| GO-2026-6612 | x/net v0.57.0 → v0.60.0 (HTTP/2 server flow control) | Critical | yes (via controller-runtime) | low: the operator disables HTTP/2 on its TLS servers unless `--enable-http2` is set, and the plain-HTTP gate does not negotiate HTTP/2 |
| GO-2026-6603, -6611, -6617 | x/net v0.57.0 → v0.60.0 (HTTP/2 server) | High | yes | low, as above |
| GO-2026-6610 | x/net v0.57.0 → v0.60.0 (HTTP/2 transport framing) | High | yes (client to the API server) | low: the API server is trusted |
| GO-2026-7051, -7052 | x/net v0.57.0 → v0.64.0; stdlib 1.27.4 → 1.27.5 | not rated | yes | client paths to the API server |
| GO-2026-7037, -7038, -7039, -7049 | stdlib 1.27.4 → 1.27.5 (`net/http`, `encoding/json`, `mime/multipart`) | not rated | yes | the gate's HTTP server parses requests from in-cluster callers (see KI-4) |
| GO-2026-6348 | grpc v1.82.1 → v1.83.1 | High (grype reported two grpc advisories as High) | reported via a shared buffer package | none in practice: CapacityOps runs no gRPC server |
| GO-2026-6974, GO-2026-6505 | OpenTelemetry v1.44.0 → v1.45.0/v1.47.0 | Medium and Low (grype, OpenTelemetry advisories) | yes (initialisation only; tracing is not configured) | none known |

### Release candidate (after the update)

Remediation: Go toolchain 1.27.5; `golang.org/x/net` v0.64.0, `google.golang.org/grpc` v1.83.2, `golang.org/x/text` v0.44.0, OpenTelemetry v1.47.0, and the transitive patch and minor updates `go mod tidy` selected. No major upgrade, no Kubernetes or controller-runtime change, no code change. The resulting `go.mod` is identical to the one already exercised by the development branch's full Kind suites.

| Scan | Result |
|---|---|
| Compiled operator (`govulncheck -mode=binary bin/manager`) | **0 vulnerabilities affecting the code.** 1 in an imported package that is not called: GO-2026-6094 (`github.com/google/cel-go` v0.29.2, fixed in v0.30.0; private JSON fields exposed through `NativeTypes`/`ParseStructTag`, which CapacityOps does not use). `cel-go` is pinned by the Kubernetes v0.37 libraries; upgrading it alone would be a minor-version change under Kubernetes, so it is tracked rather than changed |
| Source (`govulncheck ./...`) | 0 vulnerabilities affecting the code; 1 package-level finding not called (GO-2026-6094, `cel-go` v0.29.2, fixed in v0.30.0); 0 module-level. Run on 2026-12-14, govulncheck v1.1.4, go1.27.5. |

## 4. Real-cluster evidence

### Release candidate, commit `1a05eca93172c0822dde1759c9351ffb8cb7d214`

| Run | Workflow | Result |
|---|---|---|
| [49328448896](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328448896) | Tests (`make test`; lab guard 57/57) | PASS |
| [49328448805](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328448805) | Lint | PASS |
| [49328448717](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328448717) | Release validation: documentation and configuration; vulnerability scans (`govulncheck` v1.11.0, source and built binary: 0 affecting the code, GO-2026-6094 present and not called); quick start as written, 28/28 assertions | PASS |
| [49328449886](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328449886) | Kind: gate scenarios 44/44 assertions; production HPA experiment 9/9 | PASS |

The commits after it change documentation, release tooling and CI job names only. The release commit (the merge into `main`) is validated again; those run IDs are recorded on [pull request #2](https://github.com/arikle-mishmipa/capacityops/pull/2) and in the GitHub release, because a commit cannot contain the result of its own CI run.

### Earlier Phase D evidence

| Run | Commit | Scope | Result |
|---|---|---|---|
| [49137342338](https://github.com/arikle-mishmipa/capacityops/actions/runs/49137342338) | `d512ee1` | Kind: gate scenarios K01–K08 (44 assertions) and the production HPA experiment (9 assertions) | PASS 44/44 and 9/9 |
| 49129638036, 49127855968 | `491ac82`, `87e1c91` | Kind gate scenarios on earlier Phase D commits | PASS 44/44 |

The gate scenarios: K01 baseline release; K02 release blocked (`Queued`, Green at 0, no `FailedCreate`); K03 quota restored and release approved automatically; K04 promotion held, then resumed; K05 failed rollout and rollback; K06a mid-rollout revision that does not fit (records KI-3); K06b mid-rollout revision refused for storage and aborted; K07 storage conflict in enforce mode; K08 the same in audit mode. Details: [phase-d-closure.md](phase-d-closure.md) §2.

## 5. Traceability

Full tables: [PROJECT_STATUS.md, "Traceability after Phase D"](../PROJECT_STATUS.md#traceability-after-phase-d). Summary:

| Set | PASS | Partial or detection only | NOT RUN |
|---|---|---|---|
| Original acceptance tests 1–21 | 1–19 (2, 8, 10–13, 16–18 also on Kind); 20 detection only | — | 21 (Helm: no chart in this release) |
| Regression matrix T01–T25 | T01–T11, T14–T16, T20, T25; T05/T06 with a real HPA on Kind; T12 and T17 at controller level; T22 at engine level | T13 (KI-3), T21 (unit only) | T18, T19, T24 (admission and HA work, unreleased); T23 (physical capacity, cloud phase) |
| Storage S01–S14 | all 14 at unit or controller level; S02, S12, S13 also on Kind | S03, S04 not on Kind (no RWOP or RWX provisioner) | — |
