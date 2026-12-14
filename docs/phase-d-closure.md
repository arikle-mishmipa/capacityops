# Phase D closure report

Date: 2026-12-13. Branch: `feature/phase-d`. This report records the closure evidence the owner asked for before Phase D is merged: the scenario and assertion results, run IDs and artifacts, traceability, the production HPA experiment, ledger performance and the remaining limitations.

**How to read the results.** A *scenario* is one end-to-end situation (for example "a release that does not fit is held, then promoted after the quota is raised"). An *assertion* is one check inside a scenario. The Kind suite has **10 scenarios and 44 assertions**; the 44 assertions are not 44 scenarios. Every status below is one of PASS, FAIL, BLOCKED or NOT RUN, and names where it ran:
- **unit**: Go unit tests, no API server.
- **controller**: envtest, a real kube-apiserver and etcd with real quota admission. Controllers, scheduling, pod termination and Flagger are simulated by the tests.
- **Kind**: GitHub Actions, GitHub-hosted runner, a dedicated one-node Kind cluster with real controllers, quota, Flagger 1.45.0 and the CapacityOps image built from the commit.

## 1. Evidence index

| Run | Workflow | Commit | Result | Artifact (kept 14 days) |
|---|---|---|---|---|
| 49120760559 | Kind e2e | `f473b27` | FAIL after 4 assertions (test-script defect) | `kind-e2e-evidence` |
| 49121678935 | Kind e2e | `3875d1a` | 33/37 assertions (found D36) | `kind-e2e-evidence` |
| 49124786217 | Kind e2e | `5b358d5` | 43/43 assertions | `kind-e2e-evidence` |
| 49127855968 | Kind e2e | `87e1c91` | 44/44 assertions | `kind-e2e-evidence` |
| 49129638036 | Kind e2e | `491ac82` | 44/44 assertions | `kind-e2e-evidence` |
| 49133355275 | Kind e2e (`flagger` and `hpa` jobs) | `484d716` | gate 44/44; HPA FAIL 7/9 (experiment miscalibrated: the baseline did not starve production, and the raised quota was below the demand CapacityOps correctly required; see §4) | `kind-e2e-evidence`, `kind-hpa-evidence` |
| 49137342338 | Kind e2e (`flagger` and `hpa` jobs) | `d512ee1` | gate 44/44; HPA 9/9 | `kind-e2e-evidence`, `kind-hpa-evidence` |
| 49137342293, 49137342239 | Tests, Lint | `d512ee1` | PASS | — |
| 49127855908, 49127855943 | Tests, Lint | `87e1c91` | PASS | — |
| 49129638044, 49129638086 | Tests, Lint | `491ac82` | PASS | — |

Each Kind artifact holds a snapshot (Canary, ReleaseRequests, Deployments, ReplicaSets, pods, quota, policies, events) at every step, the operator and Flagger logs, and `results.tsv`. The HPA artifact adds a 5-second sample CSV per case, the load generator's JSON reports and `summary.md`. Artifacts carry no credentials: the cluster is created and destroyed inside the job, and its kubeconfig is never uploaded.

## 2. Kind scenarios and assertions (final code)

| Scenario | What it shows | Assertions | Result |
|---|---|---|---|
| K01 baseline | gate approves v2, Flagger promotes, request `Completed`, reservation released, one request despite repeated calls | 6 | PASS 6/6 |
| K02 blocked | v3 does not fit: `Queued` with a visible reason, Green at 0, no Green pod, no `FailedCreate`, Flagger waits, primary untouched | 7 | PASS 7/7 |
| K03 restored | the quota is raised: v3 approved automatically, promoted, reservation released | 3 | PASS 3/3 |
| K04 promotion hold | promotion held while the primary surge does not fit; primary untouched; reservation kept; resumes after the quota returns | 4 | PASS 4/4 |
| K05 failed rollout | Flagger rolls back a failing v5; `Failed`; reservation released once Green is gone; earlier releases stay `Completed` | 6 | PASS 6/6 |
| K06a mid-rollout revision that does not fit | v7 pushed during v6's analysis: partial Green, `FailedCreate`, Flagger fails it only at the Deployment progress deadline; primary untouched; v6 `Superseded`, its reservation released after its pods go | 6 | PASS 6/6 (the assertions record the D36 limitation; see §5) |
| K06b mid-rollout revision refused for storage | v9 would share a writable RWO claim: rollback hook answers 200, Flagger aborts, primary untouched, no reservation left | 5 | PASS 5/5 |
| K07 storage, enforce | shared writable RWO claim: `Queued`, decision `Unsafe` though capacity fits, no Green pod, evidence names the claim | 4 | PASS 4/4 |
| K08 storage, audit | the same conflict in audit mode: promoted, `StorageRisk` event, conflict recorded | 3 | PASS 3/3 |
| HPA experiment | production HPA under real load, Flagger alone versus Flagger with CapacityOps (§4) | 9 (2 validate the baseline, 7 check CapacityOps) | PASS 9/9 (run 49137342338) |

The per-assertion table is in [PROJECT_STATUS.md](../PROJECT_STATUS.md#kind-scenarios-in-github-actions-real-flagger-1450-real-controllers-and-quota).

## 3. Traceability

### 3.1 Phase D architecture decisions (D1–D36)

The project has no separate D01–D30 test series. "D" identifiers are the architecture decisions in [architecture §9](architecture.md), which now run to D36; this table records how each one is verified. Superseded decisions point to their replacement.

| Decision | Verified by | Status |
|---|---|---|
| D1 gate on `confirm-rollout`, before Green scale-up | Kind K01, K02 (Green at 0 while held) | PASS (Kind) |
| D2 leader-only decisions | superseded by D12 for correctness; the gate runs on every replica (D33) | n/a (superseded) |
| D3 reservation in request status | superseded by D12 | n/a (superseded) |
| D4 scoped quotas Unsupported | revised by D16 | n/a (revised) |
| D5 no pod watch; quota status and requeue | inspection: the controllers watch quotas, LimitRanges, HPAs, PVCs and Deployments, not pods | PASS (inspection) |
| D6 policy conflict Unsupported | revised by D15 | n/a (revised) |
| D7 toolchain pins | every CI run builds with Go 1.27.4 and lints with golangci-lint 2.15.0 | PASS (CI) |
| D8 own revision hash | refined by D20 | n/a (refined) |
| D9 Green at `maxReplicas` | revised by D14 | n/a (revised) |
| D10 audit needs no gate webhook | K08: a configured gate answers 200 in audit mode. Audit mode with CapacityOps unreachable was not run | PARTIAL (Kind); unreachable case NOT RUN (Phase E, E20) |
| D11 abort an incompatible mid-rollout revision | narrowed by D36: K06b PASS; K06a shows the uncovered case | PARTIAL (Kind) |
| D12 ledger CAS is authoritative | C01, C04, C11, T25, AT10 | PASS (controller) |
| D13 two CRDs | inspection of `config/crd` | PASS (inspection) |
| D14 HPA protection policy | engine unit tests, AT7/AT8, C13; HPA experiment §4 | PASS (unit, controller); PASS (Kind, HPA experiment §4: `NextScaleUp` headroom kept production able to scale 2 → 5 under real load) |
| D15 one policy per namespace, domains | C19 | PASS (controller) |
| D16 quota scopes modelled | 32 admission parity cases | PASS (controller) |
| D17 no placeholder pods | C25 RBAC: no pod create/delete | PASS (controller) |
| D18 four separate layers | design; admission layer not built | NOT RUN (Phase E) |
| D19 Kind only in GitHub Actions | `tests/kind/lib.sh` guard; all runs above | PASS (CI) |
| D20 deterministic identity, immutable spec | unit, C12, Phase D authorization spec | PASS (unit, controller) |
| D21 one policy per namespace by protocol | C19 | PASS (controller) |
| D22 Reserved → Active → Releasing | C08, C09, AT13 | PASS (controller); Kind K05.4, K06a.6 |
| D23 no finalizer on requests | C12 | PASS (controller) |
| D24 strict FIFO per namespace | C20 | PASS (controller) |
| D25 only planned pods offset a reservation | C21, C24 | PASS (controller) |
| D26 audit writes no ledger entry | C15; Kind K08 | PASS (controller, Kind) |
| D27 completion rule for direct requests | C13b and the sweeper spec | PASS (controller) |
| D28 batched sweeper | benchmark §6 (sweep of 256 entries: 2 writes) | PASS (controller) |
| D29 the gate creates the request | AT10; Kind K01.6 | PASS (controller, Kind) |
| D30 Canary read, not watched | AT19 (no Canary CRD) | PASS (controller) |
| D31 terminal phase newer than the entry | AT12b; Kind K05.6 | PASS (controller, Kind) |
| D32 promoted pods attributed by ReplicaSet time | AT12; Kind K01.5, K03.3 | PASS (controller, Kind) |
| D33 gate on every replica; rollback 200 only for a definite refusal | AT10 and T25 (two handlers); AT16; Kind K06b | PASS (controller, Kind with one replica); multi-replica Kind NOT RUN (Phase E, E13) |
| D34 storage preflight after capacity | S13; Kind K07.2 | PASS (controller, Kind) |
| D35 storage identity is the volume | S06 | PASS (unit, controller) |
| D36 rollback lever only once Green is ready | Kind K06a, K06b; Flagger source | PASS (Kind, measured) |

### 3.2 Original acceptance tests, T01–T25 and S01–S14

These tables are in [PROJECT_STATUS.md](../PROJECT_STATUS.md#traceability-after-phase-d), updated by this closure. Changes made by the closure:
- original 7 (Green fits but HPA headroom does not) and T05, T06 (production HPA scales during a release; HPA starvation by quota): **PASS (Kind)**, measured with a real HPA, metrics-server and a load generator (§4), in addition to the earlier envtest results.
- the HPA experiment is listed as its own scenario.

## 4. Production HPA experiment (Flagger alone versus Flagger with CapacityOps)

Run 49137342338 (commit `d512ee1`), job "Production HPA, Flagger alone vs with CapacityOps"; artifact `kind-hpa-evidence` (`hpa/summary.md`, one CSV sample every 5 s per case, the load generator's JSON reports, snapshots and events). Script: [`tests/kind/hpa.sh`](../tests/kind/hpa.sh). This is **real HPA scaling**, not manual scaling.

**Setup (identical in both cases).**
- One-node Kind cluster, Flagger 1.45.0 Blue/Green (`provider: kubernetes`), metrics-server 0.9.0.
- Production `podinfo-primary`: 50m CPU request per pod. Real HPA: min 2, max 5, target 50% CPU, scale-down stabilization 30 s. Flagger copies the HPA to the primary.
- ResourceQuota `requests.cpu: 250m`: room for production at its maximum (5 × 50m), or for Green (2 × 50m) plus only 3 production pods.
- Load: fortio inside the cluster, 2,500 requests/s, 32 connections, four 30-second segments, against the production Service. Latency and errors are measured by the client.
- Case A: no gate webhooks. Case B: the three CapacityOps webhooks, enforce mode, `NextScaleUp` protection.

**Procedure.** Release v2, then start the load. Case B: after the load, raise the quota to 800m (100m used + 150m protected headroom for 2 → 5 pods + 350m release demand, Green and promotion, rounded up) and let the queued release continue.

**Results** (`summary.md` from the artifact):

| Measurement | A: Flagger alone | B: Flagger + CapacityOps |
|---|---|---|
| Production HPA desired replicas (max) | 5 | 5 |
| Production available replicas (max) | **3** | **5** |
| Seconds with production below its HPA's desired count | **120** | 5 (one sample interval) |
| Green replicas (max) | 2 (during the load) | 0 during the load; 2 after the quota raise |
| HPA CPU utilization (max %) | 169 | 184 |
| `FailedCreate` events (quota rejections) | **16**, all for production (`podinfo-primary-*`) pods | **0** |
| HTTP requests (see note) | 224,928 | 223,775 |
| HTTP errors | 0 (0.0 %) | 0 (0.0 %) |
| Latency p50 / p90 / p99, worst 30 s segment | 0.6 / 1.5 / 38.8 ms | 0.7 / 24.0 / 96.4 ms |
| Achieved QPS (mean of segments) | 2,499.9 | 2,485.8 |
| Rollout outcome and duration | **Canary Failed** after 169 s | Succeeded; 384 s from the release, 190 s after the quota raise |
| ReleaseRequest lifecycle (UTC) | — | Queued 17:21:01 → Approved 17:24:07 → Deploying 17:24:12 → Completed 17:27:12; ledger entry written at approval, removed at completion |

**Note (added for v1.0.0-alpha.1).** The request, latency and QPS rows above cover only three of the four load segments of each case: the report script silently dropped one unreadable segment per case. Recomputed from all four: 299,904 and 298,751 requests, zero errors, latency unchanged, mean QPS 2,499.9 and 2,489.0. See [benchmarks.md](benchmarks.md) §1.

**What the timelines show** (CSV samples):
- **A.** Flagger scaled Green to 2 at 17:17:19, using 100m of the 250m quota. Under load the HPA asked for 5 production pods at 17:18:05; quota admission refused the extra pods (`exceeded quota: compute, requested: requests.cpu=50m, used: 250m, limited: 250m`), and production stayed at 3 available for the rest of the load. Flagger then failed the release itself: at every interval it checks the primary, which reported "3 out of 5 new replicas have been updated", and at 17:19:59 it logged "Canary failed! Scaling down podinfo.hpa-a". So without CapacityOps, the release both starved production and failed.
- **B.** The gate queued v2 at 17:21:01 (Green plus the `NextScaleUp` headroom did not fit), so Green stayed at 0. The HPA asked for 5 at 17:21:45 and production had 5 available within one sample. After the load and the quota raise, the queued request was re-evaluated automatically, approved, deployed and completed; the reservation was released.

**Assertions** (results file `results-hpa.tsv`):

| ID | Assertion | Result |
|---|---|---|
| HPA-A.1 | baseline valid: production below its HPA's desired count for at least 20 s | PASS |
| HPA-A.2 | baseline valid: quota refused production (primary) pods while Green held quota | PASS |
| HPA-B.1 | release queued: Green plus `NextScaleUp` headroom does not fit | PASS |
| HPA-B.2 | no Green pod created while production scaled | PASS |
| HPA-B.3 | production HPA reached the replicas it asked for | PASS |
| HPA-B.4 | no `FailedCreate` event in the namespace | PASS |
| HPA-B.5 | the queued release is approved after the load and the quota raise | PASS |
| HPA-B.6 | Flagger promotes v2 | PASS |
| HPA-B.7 | reservation released after the rollout | PASS |

**Interpretation and limits.**
- The measured benefit is **production scaling capacity under quota**: production reached its HPA target, and no pod creation was refused. The cost is release delay: the release waited until capacity existed.
- **Latency is not evidence either way.** All pods share one Kind node's CPUs, so more replicas do not add CPU. Case B's worst segment (p90 24 ms, p99 96 ms) is the segment in which the HPA scaled from 2 to 5 at 184% utilization; its other segments were p90 1.0 ms and p99 about 1.9 ms, the same as case A's. Neither case returned an HTTP error.
- One run per case, on a single node. It shows behaviour, not statistics.
- The first attempt (run 49133355275, commit `484d716`) failed two assertions. In that run the baseline was too mild: production wanted only 3 pods and was never starved. The raised quota of 600m was also below the 700m CapacityOps correctly required, because the promotion stage replaces the protected production pods. The experiment was recalibrated (higher load, maximum 5, raised quota 800m) in `d512ee1`. The operator was not changed.

**Recovery after the failure in case A.** Flagger scaled Green to 0 and left the primary as it was (§5). Whether production then reached 5 pods was not measured: sampling stopped when the rollout ended.

## 5. Mid-rollout revisions and Flagger's recovery after `ProgressDeadlineExceeded`

This is an accepted Phase D limitation and a mandatory Phase E defect. **A short `progressDeadlineSeconds` is a mitigation, not a solution**: it only shortens the time a partial Green holds quota.

What Kind run 5 (49129638036) recorded for K06a, from the Flagger log (times UTC):

| Time | Event |
|---|---|
| 15:55:36 | v6 released; confirm-rollout answered 200 at 15:55:40.7 |
| 15:55:40 | v7 (1 CPU per pod) pushed to the target during v6's analysis |
| 15:55:50.5 | Flagger: "New revision detected! Restarting analysis". It does **not** call `confirm-rollout` again |
| 15:56:00 – 15:56:40 | every 10 s: "canary deployment podinfo.e2e not ready: waiting for rollout to finish: 1 out of 2 new replicas have been updated". The target created one v7 pod; quota refused the second (`FailedCreate`). The rollback hook is never called: `IsCanaryReady` returns before `runRollbackHooks` |
| 15:56:50.5 | "deployment "podinfo" exceeded its progress deadline" → "Canary failed! Scaling down podinfo.e2e" (60 s deadline) |
| 15:57:00 | v8 pushed; confirm-rollout called and answered normally; the next rollout ran |

Flagger's behaviour after the failure:
- The Canary phase is `Failed`. The primary is never touched; it kept serving v4 throughout (K06a.2).
- Green (the target Deployment) is scaled to 0, which frees the quota held by the partial v7 pod (K06a.5).
- Flagger does not retry v7. The Canary stays `Failed` until the target's template changes again; the next change (v8) starts a normal gated rollout.
- CapacityOps marks the v6 request `Superseded` and keeps its reservation counted until v6's pods are gone (K06a.4, K06a.6). No request is created for v7, because Flagger never asks.
- With the Kubernetes default deadline of 600 s, the partial Green would hold the quota for about 10 minutes instead of 70 s.

Why CapacityOps cannot fix this in Phase D: stopping the target's own rollout needs write access to the Deployment, which the operator must not have. The fix is to refuse the template change at admission while a rollout is active (Phase E, revision lock).

## 6. Ledger performance

Command: `CAPACITYOPS_BENCH=1 go test -timeout 20m ./internal/controller/ -ginkgo.focus "ledger benchmark" -v` (envtest k8s 1.37.0, macOS arm64, one run, 35 s). Source: [`internal/controller/ledger_bench_test.go`](../internal/controller/ledger_bench_test.go).

For each size N, the policy ledger is filled to N entries (one real approval, the rest active entries of another namespace). Then the test measures one approval, one no-op reconcile, k = min(8, N) requests from different namespaces reconciled at the same time by two reconcilers (two replicas), and a sweep of N orphaned entries. API calls and writes are counted by a wrapper around the client; conflicts are HTTP 409 answers.

| Entries | Ledger JSON | Approval | API calls (writes) | No-op reconcile | Calls (writes) | Contended requests | Wall time | Calls (writes) | 409 conflicts | Sweep | Calls (writes) | Alloc per approval | Alloc per sweep | Heap after |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 3.8 KB | 108 ms | 17 (2) | 69 ms | 12 (0) | 1 | 89 ms | 17 (2) | 0 | 58 ms | 10 (2) | 0.5 MiB | 0.3 MiB | 7.3 MiB |
| 10 | 25.6 KB | 97 ms | 17 (2) | 28 ms | 12 (0) | 8 | 0.95 s | 528 (44) | 28 | 75 ms | 55 (2) | 1.4 MiB | 1.2 MiB | 7.4 MiB |
| 50 | 122.5 KB | 136 ms | 17 (2) | 25 ms | 12 (0) | 8 | 2.30 s | 528 (44) | 28 | 0.42 s | 255 (2) | 3.9 MiB | 5.3 MiB | 7.8 MiB |
| 100 | 243.7 KB | 362 ms | 17 (2) | 99 ms | 12 (0) | 8 | 4.41 s | 528 (44) | 28 | 0.87 s | 505 (2) | 6.6 MiB | 10.4 MiB | 8.1 MiB |
| 256 | 621.8 KB | 405 ms | 17 (2) | 36 ms | 12 (0) | 8 | 8.65 s | 528 (44) | 28 | 1.97 s | 1285 (2) | 14.8 MiB | 25.8 MiB | 8.1 MiB |

What this shows:
- One approval costs a constant 17 API calls and 2 writes at every size; its latency grows with the ledger size (each write rewrites the whole object).
- A no-op reconcile writes nothing.
- Eight requests racing through two reconcilers all end with exactly one reservation each; the price is 28 conflicts and 44 writes, and the wall time grows with the object size. Conflicts are retried with fresh reads, as designed (D12).
- A sweep of 256 orphaned entries now takes about 2 s and two writes (D28; the Phase C figure was 11 s on a different measurement), but it makes about five reads per entry.
- 256 entries make a 622 KB object, well under the 1.5 MiB etcd request limit but large for every write. This is risk R13.
- Memory: allocation grows linearly with N (about 58 KB per entry per approval); the live heap after each size stays near 8 MiB.
- envtest is a single local API server with no network latency; absolute times on a real cluster will differ. One run, no repetition.

Resources: free memory 33–35% throughout; no envtest process left running.

## 7. Repository integrity, security and sanitization

- `git fsck`: no errors (only dangling local objects).
- Phase D diff (`origin/main..feature/phase-d`, 6 commits) scanned for kubeconfigs, Terraform state or variables, keys, tokens (GitHub, AWS, Google, Slack patterns), private context or account names, workstation paths and the owner's e-mail: no matches.
- No tracked file under `lab/kind/out/` or any kubeconfig. The unsanitized architecture review stays git-ignored.
- Workflows: read-only `contents` permission, actions pinned to full commit SHAs, kind binary checksum-verified, Flagger chart checksum-verified, load generator image pinned by digest, one Kind job at a time, 30-minute limit per job.

## 8. Phase A–C regression

Run on `484d716`, locally with envtest only (the later commit `d512ee1` changed only the Kind HPA scripts; its CI Tests and Lint runs passed) (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`); free memory 34–35% before and after.

| Check | Command | Result |
|---|---|---|
| Lab guard | `make test` → `test-lab` | PASS, 57 of 57 |
| Whole suite (Phase B CRD validation and 32 admission parity cases, Phase C C01–C25/AT*/T25, Phase D specs) | `go test -count=1 -v ./internal/controller/` | PASS, 127 passed, 0 failed, 1 skipped (the benchmark, which runs only with `CAPACITYOPS_BENCH=1`) |
| Engine, ledger, storage, gate, test-safety packages | `go test -count=1 ./internal/capacity/ ./internal/integrations/... ./internal/reservation/ ./internal/storage/ ./tests/utils/` | PASS |
| Full suite | `make test` | PASS |
| Race detector | `make test-race` | PASS, 0 data races |
| Lint | `make lint` | PASS, 0 issues; no rule relaxed |
| Build | `make build` | PASS |

## 9. Known limitations carried into Phase E

- **Mid-rollout revision that does not fit (D36, R30)**: a partial Green holds quota until the Deployment progress deadline. `progressDeadlineSeconds` only bounds this; it is not a solution. Mandatory Phase E defect (revision lock).
- **Audit-mode cleanup**: audit-mode Flagger requests stay `Approved` after the rollout ends. Phase E fix.
- **Unauthenticated gate (R23)**: any in-cluster pod can call the gate. It cannot choose a revision or force an approval (answers come from the live Canary, target and ledger), but it can create ReleaseRequests and load the operator. Phase E: NetworkPolicy and caller verification.
- **Logical-only reservations (R17)**: a reservation holds no Kubernetes quota. Unmanaged pods, `kubectl scale`, HPA growth and Deployments without the Flagger gate can consume it; CapacityOps detects this and cannot prevent it.
- **`rollback` fails open (R24)** when CapacityOps is down, by design.
- **Storage preflight is API-level only (R28)**: Kind's local-path driver let two pods mount one RWO volume on one node. Nothing is known about application data.
- **Queued after a mid-rollout refusal**: such a request stays `Queued` until `queueTimeout`.
- **No admission enforcement, no Helm chart, no HA on Kind, single-architecture image**: Phase E.
- Inherited: R11 mutating webhooks, R14 `NextScaleUp` covers one step, R15, R19–R22.
