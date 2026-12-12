# CapacityOps project status

Last updated: 2026-12-13 · Current phase: **Phase A complete; Phase B in progress**

CapacityOps does **not** yet protect production. There is no reservation controller, no Flagger integration and no enforcement (see the roadmap).

## Roadmap

After Phase 1, the [architecture review](docs/reviews/architecture-review-2026-12.md) replaced the original Phases 2–8 with Phases A–G (approved 2026-12-13). The original phase numbers are shown for traceability.

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + measure Flagger under quota (Experiment A) | ✅ Complete |
| A | Architecture review, test-safety fixes, decisions recorded | ✅ Complete |
| B (2) | CRD contract corrections + pure capacity engine, checked against envtest admission | ⏳ In progress |
| C (2–3) | Ledger in `CapacityPolicy.status`, reservations, queue, restart recovery (envtest) | ⏳ Not started |
| D (3) | Flagger lifecycle; spikes on Flagger recovery paths and placeholder pods (Kind in CI) | ⏳ |
| E (4–5) | Admission guardrails, break-glass, HA, RBAC, Helm, image CI | ⏳ |
| F (6) | Observability, all of T01–T25 automated, Experiments B/C | ⏳ |
| G (7–8) | Integration lab, GKE (approval and cost first), publication | ⏳ |

## Phase A: what was done
- **e2e safety (review F-01).** The scaffolded e2e suite no longer runs unless a dedicated cluster `capacityops-test-e2e[-suffix]` and a dedicated kubeconfig file are named explicitly (`tests/utils/safety.go`). Every `kubectl` call gets `--kubeconfig`/`--context`; child processes never see an inherited `KUBECONFIG`; `kind` refuses other cluster names. The Makefile e2e targets refuse other cluster names and write the e2e kubeconfig to `tests/e2e/out/` (git-ignored). The e2e suite was **not** run (it needs Kind).
- **envtest isolation.** `UseExistingCluster` is forced to false; `USE_EXISTING_CLUSTER=true` aborts the suite; `make test` sets `USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`. A spec checks that the API server has no nodes (a real cluster always has some).
- **Lab guard (review F-02).** `lab/kind/guard.sh` accepts only the cluster `capacityops`: exact cluster name before any `kind` call, a lab kubeconfig holding exactly the context `kind-capacityops`, a local endpoint, and an API server that reports exactly the node `capacityops-control-plane`. `make test-lab` runs `lab/kind/tests/guard_test.sh` without any cluster.
- **Decisions** D10–D20 recorded in [architecture §9](docs/architecture.md#9-key-decisions).
- **Sanitized review** published as `docs/reviews/architecture-review-2026-12.md`. The unsanitized original stays local and git-ignored.

## Phase A test results (executed 2026-12-13)

| Test | Command | Result |
|---|---|---|
| e2e target validation (13 cases) and command pinning | `go test ./tests/utils/` | PASS |
| e2e suite refuses without a dedicated target | `go test -tags e2e ./tests/e2e/` with no variables, and with `KIND_CLUSTER=kind` | PASS (refused before any command ran) |
| Lab guard | `make test-lab` | PASS, 57 checks |
| Lab guard against the other Kind clusters on the development machine (names not published) | `LAB_GUARD_EXTRA_REJECT=… bash lab/kind/tests/guard_test.sh` | PASS, 81 checks, all of them rejected |
| envtest isolation | `make test` (envtest specs) | PASS |
| Full suite | `make test` | PASS |

## Owner decisions (2026-12-13)
- Revised roadmap approved; Phase A before Phase B; only Phases A and B authorized.
- Approved: audit mode without a gate webhook (D10); block or abort an incompatible new revision mid-rollout while preserving production (D11); `CapacityPolicy.status` as the authoritative ledger with `resourceVersion` compare-and-swap (D12); two CRDs (D13); HPA protection modes with `NextScaleUp` default (D14); one policy per namespace with platform-neutral constraint domains (D15); GitHub Actions for future Kind tests, with resource, concurrency and time limits (D19).
- Placeholder pods: future isolated investigation only, no implementation and no pod permissions (D17).
- Git history is **not** rewritten. The stopped local lab container is left untouched.

## Phase 1: what was done
- `lab/kind`: one-node cluster `capacityops` with an isolated kubeconfig; Flagger chart and image 1.45.0 (`meshProvider=kubernetes`, no Prometheus/mesh); lab webhook recorder; watch-based recorder and report; experiments E1–E14; `run-all.sh`, `verify.py`, `down.sh`. All images pinned by digest.
- Results and evidence: [docs/experiments/phase1](docs/experiments/phase1/README.md).
- Architecture corrected from measurements: §3 (Flagger contract), §5.2/5.3 (formulas), §6 (identity, supersede, reservation release), §7 (audit mode), §10 (risks R1–R9), decisions D8–D9.
- No CapacityOps controller code was written. No GCP resources were created.
- Metrics Server (chart 3.14.0) was installed only inside E3 and E13 and uninstalled by them.

## Test results (actually executed)

| What | Result |
|---|---|
| E1–E13 on the first lab cluster | run; findings recorded; `verify.py` written from them |
| `down.sh` → `up.sh` → `run-all.sh` on a fresh cluster | ✅ `verify.py` 37/37 |
| E7 rerun (script fix) + E14 on that cluster | ✅ `verify.py` 42/42 over the full result set (E14 run once) |
| `make test`, `make lint`, `make build` after the Makefile change | ✅ envtest suite ok, 0 lint issues, build ok |

Mandatory acceptance tests 1–21: **none executed** (they need the operator; Phases 2–6). Phase 1 observations of related Flagger behaviour do not count as passing them.

## Key facts for the next implementer (do not re-research)
1. `confirm-rollout` `checksum` is **not** the release identity (previous revision after `Succeeded`/`Initialized`, new one after `Failed`, unchanged while `Waiting`). Hash the target pod template yourself.
2. No new gate call for a revision pushed during `Progressing`. A manifest with `replicas` creates Green pods with no gate call.
3. Green size: target `replicas` > 0, else primary replicas (no HPA), else HPA `minReplicas`; the HPA can then grow it to `maxReplicas`.
4. Promotion can need all `N_p` new pods at once (terminating pods stay charged). One refused create can stall it through ReplicaSet backoff.
5. Failed promotion leaves Green running. Release reservations by pods, not by phase.
6. `rollback` (abort, polled in `Progressing`) and `confirm-promotion` (hold) work as levers.

## Phase 1 decisions (resolved 2026-12-13)
- D9 conservative demand: `S` kept, `N_g` revised to Green's starting replicas (D14).
- Audit mode without a gate webhook: approved (D10).
- Enforce mode aborts unapproved mid-rollout revisions: approved, without touching production (D11).

## Defects found and fixed in Phase 1 (lab tooling)
- The watch recorder assumed pretty-printed JSON and captured nothing; the first baseline run was discarded.
- E7 exited non-zero on its own expected outcome; E12 created two revisions of the node-shortage Deployment. Both fixed and rerun.

## Defects from Phase 0, fixed in Phase 1
- Workstation-specific notes were moved out of `CLAUDE.md` into a git-ignored local file.
- Scaffolded Makefile targets used the current kubectl context. The Makefile now exports the lab kubeconfig.

## Open risks and unknowns
See architecture §10 (R1–R9). Also:
- `ResourceQuota` memory, limits, pod count and multiple quotas not yet exercised.
- `trackedConfigs`-driven releases not exercised.
- Kind node is Kubernetes 1.34; client libraries are 0.37. No problem seen, but no operator ran yet.
- Scoped quotas are `Unsupported`; mutating webhooks that change resources are undetectable.
- The scaffolded `tests/e2e` is guarded (Phase A) but still only checks the metrics endpoint; rewrite it in Phase D/E before relying on it.

## Architectural deviations from the brief
- None in scope. The calculation and identity rules written in Phase 0 were wrong in places and are corrected (above).

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- `3094768` docs: record Phase 0 CI results
- `69fd79a` Phase 1: Kind lab and measurements (CI: Tests run 48200416505 and Lint run 48200416469, both success)

## Next phase
Phase B: CRD contract corrections and the pure capacity engine (no controller, no reservations).
