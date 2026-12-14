# Benchmarks

Measured evidence for **v1.0.0-alpha.1**. Every number here comes from a recorded run; nothing is extrapolated. Each result names the commit and run it came from. Results from different commits are never combined into one figure.

## 1. Production HPA under quota: Flagger alone versus Flagger with CapacityOps

### Source (primary evidence: the release candidate)

| | |
|---|---|
| CI run | [49328449886](https://github.com/arikle-mishmipa/capacityops/actions/runs/49328449886), job "Production HPA, Flagger alone vs with CapacityOps", 2026-12-14 |
| Tested commit | `1a05eca93172c0822dde1759c9351ffb8cb7d214`. The commits after it up to the release commit change documentation, release tooling and CI job names only |
| Evidence | artifact `kind-hpa-evidence`: `hpa/summary.md`, one CSV sample every 5 s per case, the load generator's JSON reports, snapshots and Events. GitHub deletes artifacts 14 days after the run; the figures are recorded here |
| Script | [`tests/kind/hpa.sh`](../tests/kind/hpa.sh), report [`tests/kind/hpa_report.py`](../tests/kind/hpa_report.py) |

An earlier run of the same experiment is kept below as [historical evidence](#historical-run-before-the-dependency-update).

### Environment

- GitHub-hosted `ubuntu-latest` runner, one-node Kind v0.30.0 cluster, node image `kindest/node:v1.34.0` (pinned by digest in [`lab/kind/versions.env`](../lab/kind/versions.env)).
- Flagger 1.45.0, Blue/Green, `provider: kubernetes`, no Prometheus. metrics-server 0.9.0.
- CapacityOps built from the tested commit, one replica.

### Initial conditions (identical in both cases)

- Production `podinfo-primary`: 50m CPU request per pod. Real HPA: min 2, max 5, target 50% CPU, scale-down stabilization 30 s. Flagger copies the HPA to the primary.
- ResourceQuota `requests.cpu: 250m`: room for production at its maximum (5 × 50m), or for Green (2 × 50m) plus only 3 production pods.
- Case A: the Canary has no gate webhooks. Case B: the three CapacityOps webhooks, policy in enforce mode, `hpaProtection: NextScaleUp`.

### Method

1. Release v2 (change the target's pod template), then start the load.
2. Load: fortio inside the cluster, 2,500 requests/s, 32 connections, four 30-second segments, against the production Service. Latency and errors are measured by the client.
3. Sample the HPA, Deployments, quota usage, Events, Canary phase and ReleaseRequest phase every 5 s.
4. Case B only: after the load, raise the quota to 800m and let the queued release continue.

This is real HPA scaling driven by CPU load, not manual scaling.

### Results

| Measurement | A: Flagger alone | B: Flagger + CapacityOps |
|---|---|---|
| Production HPA desired replicas (max) | 5 | 5 |
| Production available replicas (max) | **3** | **5** |
| Seconds with production below its HPA's desired count | **115** | **5** (one sample interval) |
| Green replicas (max) | 2, during the load | 0 during the load; 2 after the quota raise |
| Pod creations refused by quota (`FailedCreate`) | **16**, all production pods | **0** |
| HTTP requests (all four 30 s segments) | 292,848 | 295,217 |
| HTTP errors | 0 (0.0%) | 0 (0.0%) |
| Latency p50 / p90 / p99, worst 30 s segment | 0.7 / 13.6 / 98.5 ms | 0.8 / 51.3 / 96.5 ms |
| Release outcome | Flagger failed the release after 171 s | queued, then promoted and completed; 382 s from the release, 187 s after the quota raise |

Derived figures for this run:
- Time below the desired replica count: 115 s → 5 s, a reduction of about **95.7%** ((115 − 5) / 115).
- Quota-refused pod creations: 16 → 0, a reduction of **100%**.

### Historical run, before the dependency update

Run [49137342338](https://github.com/arikle-mishmipa/capacityops/actions/runs/49137342338), commit `d512ee1`, same environment and method. Its operator source code is the same as this release's; its Go dependencies are older. It is a separate experiment and its figures are not combined with the ones above.

| Measurement | A: Flagger alone | B: Flagger + CapacityOps |
|---|---|---|
| Production available replicas (max; HPA wanted 5) | 3 | 5 |
| Seconds below the desired count | 120 | 5 (about 95.8% less) |
| Pod creations refused by quota | 16 | 0 |
| HTTP requests (all four 30 s segments) | 299,904 | 298,751 |
| HTTP errors | 0 | 0 |
| Latency p50 / p90 / p99, worst 30 s segment | 0.6 / 1.5 / 38.8 ms | 0.7 / 24.0 / 96.4 ms |
| Release outcome | failed after 169 s | completed after 384 s |

**Correction.** The summary that run produced counted 224,928 and 223,775 requests. `kubectl logs` had interleaved a fortio message into the JSON of one load segment in each case, and the report script dropped that segment without saying so. The request totals and latency above are recomputed from all four segments of each case using the run's raw logs. Errors stay at zero and latency is unchanged; the replica and quota figures never came from those logs. The script now removes the message and fails on any segment it cannot read.

### Interpretation and limits

- The measured benefit is **production scaling capacity under quota**: with CapacityOps, production reached its HPA target and no pod creation was refused. The cost is **release delay**: the release waited until capacity existed.
- **No effect on errors or user-visible availability is claimed.** Both cases served every request without an HTTP error.
- **Latency is not evidence either way.** All pods share one node's CPUs, so more replicas add no CPU, and the worst-segment figures differ widely between the two runs even for the same case (p90 of case A: 1.5 ms and 13.6 ms).
- Each run is one trial per case on one node. It shows behaviour, not statistics. It does not predict results for other workloads, quota shapes, clusters or production environments.
- An earlier attempt (run 49133355275) was miscalibrated: its baseline never starved production. The experiment was recalibrated in `d512ee1`; the operator was not changed. Run 49319421456 on this release branch gave 115 s and 5 s, 16 and 0, but its report had the dropped-segment fault, so it is not used.

### Reproduce

Fork the repository and run the **Kind e2e** workflow (`workflow_dispatch`, suite `hpa`); it creates and deletes its own Kind cluster on a GitHub-hosted runner. The scenario script is [`tests/kind/hpa.sh`](../tests/kind/hpa.sh). The Kind scripts refuse to run outside GitHub-hosted runners by design.

## 2. Reservation ledger cost

### Source

| | |
|---|---|
| Command | `CAPACITYOPS_BENCH=1 go test -timeout 20m ./internal/controller/ -ginkgo.focus "ledger benchmark" -v` |
| Code | [`internal/controller/ledger_bench_test.go`](../internal/controller/ledger_bench_test.go) |
| Tested commit | `484d716` (operator code identical to the release baseline) |
| Environment | envtest (a real kube-apiserver 1.37.0 and etcd, no controllers), macOS arm64, one run |

For each size N, the policy ledger is filled to N entries. The test then measures one approval, one no-op reconcile, k = min(8, N) requests from different namespaces reconciled concurrently by two reconcilers, and a sweep of N orphaned entries. API calls are counted by a client wrapper; conflicts are HTTP 409 answers.

| Entries | Ledger JSON | Approval | API calls (writes) | No-op reconcile | Concurrent requests | Wall time | Calls (writes) | 409 conflicts | Sweep | Heap after |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 3.8 KB | 108 ms | 17 (2) | 69 ms, 0 writes | 1 | 89 ms | 17 (2) | 0 | 58 ms | 7.3 MiB |
| 10 | 25.6 KB | 97 ms | 17 (2) | 28 ms, 0 writes | 8 | 0.95 s | 528 (44) | 28 | 75 ms | 7.4 MiB |
| 50 | 122.5 KB | 136 ms | 17 (2) | 25 ms, 0 writes | 8 | 2.30 s | 528 (44) | 28 | 0.42 s | 7.8 MiB |
| 100 | 243.7 KB | 362 ms | 17 (2) | 99 ms, 0 writes | 8 | 4.41 s | 528 (44) | 28 | 0.87 s | 8.1 MiB |
| 256 | 621.8 KB | 405 ms | 17 (2) | 36 ms, 0 writes | 8 | 8.65 s | 528 (44) | 28 | 1.97 s | 8.1 MiB |

- An approval costs a constant 17 API calls and 2 writes; its latency grows with the ledger size because every write rewrites the whole object.
- Eight concurrent requests through two reconcilers each end with exactly one reservation; the price is 28 conflicts, retried with fresh reads.
- 256 entries (the maximum) make a 622 KB object, below the 1.5 MiB etcd request limit but large for every write (risk R13).
- envtest has no network latency; absolute times on a real cluster will differ.

## 3. Development evidence (not release evidence)

The unmerged development branch has its own Kind runs, including a repeat of the HPA experiment with additional protections. Those runs test code that is **not** in v1.0.0-alpha.1 and are not quoted here. They will become release evidence only for a release that contains that code.
