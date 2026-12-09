# CapacityOps project status

Last updated: 2026-12-09 · Current phase: **Phase 1 complete; awaiting approval for Phase 2**

## Phases

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + measure Flagger under quota (Experiment A) | ✅ Complete |
| 2 | Operator, CRDs, capacity engine | ⏳ Not started |
| 3 | Flagger integration, queue, logical reservations | ⏳ |
| 4 | Security, recovery, automated acceptance tests | ⏳ |
| 5 | Helm chart, Docker image, GitHub Actions | ⏳ |
| 6 | Local validation, Experiments B/C, measured results | ⏳ |
| 7 | Terraform + GKE validation (requires approval and costs) | ⏳ |
| 8 | Final docs and published artifacts | ⏳ |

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

## Decisions awaiting the user (proposed, recorded in architecture)
- **D9 conservative demand:** `Required = N_g × P_new + N_p × P_new`, with `N_g` = HPA `maxReplicas` when autoscaled. Safer, but queues more releases than a `maxSurge`-based estimate.
- **Audit mode without a gate webhook** (§7), so that a CapacityOps outage never holds audit-mode rollouts.
- **Enforce mode aborts unapproved mid-rollout revisions** through the `rollback` webhook (R5). This is an active intervention in a running rollout.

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
- The scaffolded `tests/e2e` still creates its own cluster; rewrite it in Phase 4 before using it.

## Architectural deviations from the brief
- None in scope. The calculation and identity rules written in Phase 0 were wrong in places and are corrected (above).

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- `3094768` docs: record Phase 0 CI results
- `69fd79a` Phase 1: Kind lab and measurements (CI: Tests run 48200416505 and Lint run 48200416469, both success)

## Next phase
Phase 2: capacity engine (`internal/capacity`, pure, table-tested) and the ReleaseRequest/CapacityPolicy controller for direct (non-Flagger) requests. Recommended model: Opus.
