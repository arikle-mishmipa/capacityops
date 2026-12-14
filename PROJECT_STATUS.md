# CapacityOps project status

Last updated: 2026-12-14 · Current phase: **Phase E complete on `feature/phase-e` (not merged; awaiting approval)**. Phase D is merged to `main` (PR #1).

CapacityOps protects **Flagger-managed Blue/Green releases** in enforce mode, verified on Kind with real Flagger:
- a release that does not fit, or that would share persistent storage unsafely, is held before Green is scaled up, and a promotion that no longer fits is held;
- from Phase E, the approved revision is **locked in place by a ValidatingAdmissionPolicy** before the gate answers 200, so a new revision (kubectl, GitOps, label or annotation changes, delete and recreate) cannot start pods mid-release; production scaling, pods, status, the primary and Flagger's own operations are never matched;
- the gate accepts calls only from verified Flagger pods, behind a NetworkPolicy; break-glass grants are authorized, scoped and expiring;
- it ships as a Helm chart (two replicas, leader election, PDB) and a multi-arch image (amd64 and arm64, runtime-verified, SBOM, scanned, not published).

It does **not** reserve real quota: reservations are logical, and workloads that are not CapacityOps releases (unmanaged Deployments, pods, scaling) still consume quota freely. See the Phase E limitations.

## Roadmap

After Phase 1, the [architecture review](docs/reviews/architecture-review-2026-12.md) replaced the original Phases 2–8 with Phases A–G (approved 2026-12-13). The original phase numbers are shown for traceability.

| Phase | Scope | Status |
|---|---|---|
| 0 | Environment, GitHub repo, scaffolding, architecture, CRD contract | ✅ Complete |
| 1 | Kind lab + measure Flagger under quota (Experiment A) | ✅ Complete |
| A | Architecture review, test-safety fixes, decisions recorded | ✅ Complete |
| B (2) | CRD contract corrections + pure capacity engine, checked against envtest admission | ✅ Complete |
| C (2–3) | Ledger in `CapacityPolicy.status`, reservations, queue, restart recovery (envtest) | ✅ Complete |
| D (3) | Flagger gate and lifecycle, storage preflight (Kind in CI) | ✅ Complete (merged to `main`, PR #1) |
| E (4–5) | Admission guardrails, break-glass, HA, RBAC, Helm, image CI | ✅ Complete (branch `feature/phase-e`, not merged) |
| F (6) | Observability, all of T01–T25 automated, Experiments B/C | ⏳ |
| G (7–8) | Integration lab, GKE (approval and cost first), publication | ⏳ |

## Phase E: what was done

Design record: [docs/phase-e.md](docs/phase-e.md) (admission architecture and exact guarantees, revision-lock state machine, audit lifecycle, gate security and threat model, break-glass runbook, HA, Helm, image, OpenShift readiness, results). Decisions D37–D43 and risks R31–R38 are in [architecture §9–§10](docs/architecture.md).

- **Revision lock (D37), the Phase D mid-rollout defect resolved.** A `ValidatingAdmissionPolicy` with every CapacityPolicy as a parameter refuses pod-template updates, deletes and recreates of a target that a ledger entry (Reserved or Active) holds. The gate answers 200 at enforce-mode `confirm-rollout` only after a dry-run probe is refused with the lock's message and a re-read of the target matches the approved identity. Kind: an incompatible V3 is refused before any of its pods exist (E01), including under a 40-write race (E01.6–E01.8), and Flux retries until V2 ends (E02, E03).
- **Require-gate (D43)** keeps enforced Canaries calling the gate; **status-integrity** keeps ledger and approval status and Flagger-sourced requests to CapacityOps; **breakglass** authorizes grants.
- **Gate security (D39):** NetworkPolicy plus caller verification against live Flagger pods (source IP, ServiceAccount, selector, namespace). Answers come from live state; replays of a promoted revision get 409.
- **Break-glass (D40):** `CapacityPolicy.spec.breakGlass` grants with scope, reason, requester and expiry (≤ 24 h), authorized through RBAC on the virtual resource `breakglasses`, effective while CapacityOps is down, never releasing reservations.
- **Audit lifecycle (D38):** audit requests now end Completed, Failed or Superseded, also after a restart; audit never locks or reserves.
- **Abandoned revisions:** a not-started Flagger request ends when Flagger fails the Canary after it, releasing its entry (found by Kind E25.8).
- **HA and packaging (D42):** Helm chart `charts/capacityops` 0.5.0 (two replicas, leader election, PDB, `maxUnavailable: 0`, soft topology spread, non-root with no fixed UID, read-only root FS, CRDs kept on uninstall). Pinned multi-stage Dockerfile, multi-arch OCI index built once per CI run, SPDX SBOM (syft), vulnerability scan (grype, fails on fixable High/Critical), runtime check on native amd64 and arm64 runners. Not signed or published (owner approval needed).
- **Dependencies:** Go 1.27.5; x/net, grpc, otel and x/text upgraded to clear fixable High/Critical scan findings.
- **No new CRD**; two CRDs remain. **The operator's ClusterRole is unchanged from Phase D** (generated from `config/rbac`, synced into the chart): no workload, pod, storage or scale write permission. The chart adds the standard leader-election Role and metrics-auth ClusterRole, and two ClusterRoles for people that are not bound to the operator: `<release>-breakglass` (`create` on the virtual resource `breakglasses`) and `<release>-viewer` (read-only).

### Defects found by Phase E tests and fixed
Full table: [phase-e.md §11.1](docs/phase-e.md#111-defects-found-by-the-phase-e-tests-and-fixed).
1. Replayed `confirm-rollout` for the just-promoted revision opened a reservation and a lock (Kind E16.3/E16.4). Fixed in the gate (409).
2. A request made by the rollback hook for an aborted revision was approved later and locked the target until expiry (Kind E25.8). Fixed in the controller.
3. Seven test defects (timing, shell helper, policy count), fixed in the tests; none weakened an assertion.

## Phase E test results (executed 2026-12-13 and 2026-12-14)

**Local** (macOS arm64, envtest k8s 1.37.0, no Docker, no Kind), on the final code:

| Check | Command | Result |
|---|---|---|
| Unit, lab guard, envtest (all phases) | `make test` | **PASS** |
| Race detector | `make test-race` | **PASS**, 0 data races (not proof of distributed correctness) |
| Lint | `make lint` | **PASS**, 0 issues |
| Build | `make build` | **PASS** |
| Chart | `make chart-check` (CRD/RBAC sync diff, `helm lint --strict`, render) | **PASS** |
| Phase D + E envtest | `go test ./internal/controller/ -v -ginkgo.focus "Phase D\|Phase E"` | **PASS**, 28 of 28 (Phase E 13, Phase D 15) |

Coverage (`make test`): capacity 96.3%, controller 84.8%, storage 84.6%, flagger 42.7% (the gate HTTP paths are exercised through envtest specs in the controller package and on Kind), reservation 15.9% (exercised through the controller suite), tests/utils 28.5%.

Performance: the Phase D ledger benchmark ([closure §6](docs/phase-d-closure.md)) is unchanged by Phase E; the lock adds one dry-run create and one target read to each enforce-mode approval. That added latency was not measured separately.

Memory: free memory 33–44% during the Phase E envtest runs; 34% at the end. No envtest process left running.

**Kind on GitHub Actions** (`.github/workflows/kind-e2e.yml`, one Kind job at a time, each ≤ 30 min, read-only token, image built once and never pushed):

| Run | Commit | Result |
|---|---|---|
| 49149785462 | `be3f823` | image scan failed on fixable High/Critical findings → dependency upgrade |
| 49151341170 | `be2c19e` | image ✅, HPA ✅, Flux ✅; runtime, gate, security, HA, Helm failed (test defects; replay defect found) |
| 49159063503 | `78d0b40` | 7 of 9 ✅; gate (E01.4 timing) and HA (API.3, R38) failed |
| 49169601534 | `9bd2c4e` | 8 of 9 ✅ (gate 61/61, HPA 15/15, security 38/38, HA 21/21, Flux 10/10, runtime 8/8 ×2); Helm 19/20 (E25.8: abandoned-revision defect found) |
| 49179294797 | `56581b9` | 8 of 9 ✅ (Helm 28/28, E25.8 and E25.9 included); gate 60/61: E01.8 stamped writes when kubectl returned (test bug, no lock breach) |
| 49187575627 | `2cb1fb3` | 8 of 9 ✅; gate 60/61: E01.6, the gate's first 200 came after the fixed 21 s write burst ended, so no write was refused (test bug; E01.7 and E01.8 passed) |
| **49196211214** | `92c9ab5` | **9 of 9 ✅: 189/189 Kind checks** (gate 61, HPA 15, security 38, HA 21, Helm 28, Flux 10, runtime 8 ×2; image scan clean) |

Each run uploads sanitized evidence artifacts (`kind-*-evidence`: results.tsv, step log, snapshots, operator and Flagger logs; `capacityops-image`: OCI archives, SBOMs, scan reports).

E01–E30 with expected outcome, actual outcome and evidence: [phase-e.md §11.2](docs/phase-e.md#112-e01e30).

### Traceability changes after Phase E
Rows not listed keep their Phase D status (tables below).

| Ref | Phase E evidence | Status |
|---|---|---|
| Original 14, T09 (restart recovery) | Kind E12 (leader killed with reservations), rolling upgrade (UPG.1–4), reinstall (E25.7–E25.9), API outage (API.1–5) | **PASS (controller, Kind)** |
| Original 20, T15 (unmanaged workload) | lock refuses new revisions of reserved targets only; unmanaged pods and Deployments still consume quota (detected, not prevented) | PASS, detection only (unchanged by design) |
| Original 21 (Helm install and upgrade) | Kind E23–E25: install, config change, upgrade, failed upgrade, rollback, uninstall, reinstall | **PASS (Kind)** |
| T13 (new commit during a deployment) | Kind E01, E02/E03 (Flux), E22: refused before any pod; applied after the release | **PASS (Kind)** (was PARTIAL) |
| T18 (Deployment outside Flagger) | E26: unmanaged Deployments are admitted and not gated, by design; a direct ReleaseRequest is the supported non-Flagger path (E28/E29) | PASS for the documented scope; not gated |
| T19 (operator down during production scaling) | Kind E11: primary scaled through the scale subresource and pods replaced with CapacityOps down; Kind E04: real HPA scaling under the lock with CapacityOps up | PARTIAL: real HPA with CapacityOps down was not run |
| T21 (admission webhook unavailable) | no webhook (D41); the policies run in the API server; E11 (operator down), API outage (API.1–5), R38 window measured | **PASS (Kind)** for the VAP design |
| T24 (recovery during an active reservation) | Kind E27, E11 | **PASS (Kind)** |
| T25 (concurrency across replicas) | Kind E13 (two replicas, three concurrent releases, room for two) | **PASS (controller, Kind)** |
| T12 (failed promotion leaves Green) | unchanged | PASS (controller); not reproduced on Kind |
| T23 (no eligible node) | — | NOT RUN (Phase G) |

## Phase E known limitations
- **Reservations are still logical.** Unmanaged pods, unmanaged Deployments and scaling consume quota without asking CapacityOps (R17). The lock protects only the revision of targets that hold a reservation.
- **The lock lags the release end by a few seconds** (4 s measured): changes in that window are refused and retried by GitOps.
- **R38:** right after an API server start, the lock policy can fail closed for every Deployment template change outside the excluded namespaces until CRD discovery completes (seen once; 0 s measured in the next run). Pods, scaling and status are unaffected.
- **R31:** with several API servers, a lagging informer can admit a change for a short time after the lock is confirmed on another API server; the probe and re-read narrow, but do not close, the window.
- **Gate authentication is network identity, not cryptography** (Flagger 1.45.0 sends no credentials). A pod running as Flagger's ServiceAccount in Flagger's namespace is trusted. No TLS between Flagger and the gate.
- **R33:** an expired break-glass grant still unlocks while CapacityOps is down (the status that marks it Expired is written by the operator).
- **Two independent admission decisions are not atomic**: the lock and the ledger are consistent only through the probe-then-answer protocol, not a transaction.
- **Image not signed or published**; signing is designed (keyless cosign at publication) but needs owner approval.
- **Not run:** real HPA with CapacityOps down (T19), no-eligible-node (T23), OpenShift, RWOP/RWX on Kind, multi-API-server clusters.
- Inherited: storage checks are API-level only (R28); `NextScaleUp` is one step (R14); mutating webhooks are not detected (R11).

## Proposed Phase F plan (not started; needs approval)

**Scope: observability and full regression.**
- Prometheus metrics endpoint with the agreed bounded-cardinality contract (decisions, reasons, queue length, reserved quantities, lock and gate latency, conflicts, break-glass use); no Prometheus or Grafana installed.
- Automate T01–T25 end to end on Kind where Kind can show them; record T23 as Phase G.
- Experiments B and C as repeatable CI jobs with before/after tables.
- Candidates from Phase E: narrow the lock policy to selected namespaces to shrink R38; measure the lock's added approval latency; real HPA scaling with CapacityOps down (T19).

**Entry criteria:** Phase E approved; decision on merging `feature/phase-e`.
**Exit criteria:** metrics contract implemented and tested; T01–T25 each PASS, BLOCKED with a reason, or assigned to Phase G; no regression.
**Rollback:** revert Phase F commits; metrics are additive.
**Resources:** envtest locally; Kind only in GitHub Actions with the same limits.
**Recommended model:** Claude Opus.

## Phase D: what was done

**What CapacityOps can and cannot do after Phase D.**

It can:
- act as Flagger's `confirm-rollout`, `confirm-promotion` and `rollback` webhook, answering only from the authoritative ledger;
- hold a Blue/Green release that does not fit, with Green at zero replicas and the reason visible on the ReleaseRequest, and let it through automatically when capacity returns;
- follow the Canary to completion or rollback and release the reservation only after Green's pods are gone;
- hold a promotion that no longer fits, and abort a revision pushed mid-rollout that does not fit (enforce mode), without touching production;
- refuse a release whose pods would share persistent storage unsafely with running pods (storage preflight, API level).

It does **not**:
- enforce anything at admission (Phase E): Deployments without the Flagger webhooks, manual scaling and unmanaged pods bypass it;
- hold real quota: reservations are logical;
- protect the gate endpoint with a NetworkPolicy or TLS yet (Phase E, R23);
- understand application data, or verify what a storage driver actually allows.

### API (`api/v1alpha1`, regenerated)
- `ReleaseRequest.status.storage`: decision (`NotApplicable`, `Safe`, `Conflict`, `Unknown`, `Unsupported`), reason code, message, digest, up to 16 volumes and 16 issues. Printer column `Storage` (wide).
- New decision `Unsafe`, condition `StorageSafe`, reason codes `CanarySucceeded`, `CanaryFailed`, `CanaryNotFound`, `FlaggerNotInstalled`, `PromotionHeld`, `StorageConflict`, `RevisionNotAuthorized`, and the storage codes `SharedWritableVolume`, `ExclusiveVolumeConflict`, `PotentialMultiAttachConflict`, `UnknownStorageIdentity`, `UnsupportedStorageConfiguration`, `StorageCompatibilityUnknown`.
- Ledger entries: evidence gains `storageDecision` and `storageDigest`; entries gain `attributablePromotedPods`.

### Code
- **`internal/integrations/flagger`** (new): the gate HTTP server (own port 8090, ClusterIP Service `capacityops-gate`, body, time and concurrency limits), the Canary reader with discovery, and deterministic ReleaseRequest creation (architecture §3.1).
- **`internal/storage`** (new, pure): volume identity, per-stage users and the access-mode rules (architecture §5.10).
- **`internal/reservation`**: `LoadStorage` (uncached PVC, PV, StorageClass and pod reads); promoted-pod attribution in the snapshot; `RefreshOutstanding` offsets attributed promoted pods.
- **`internal/controller`**: `Gate` and `NamespaceMode` for the HTTP adapter (`releaserequest_gate.go`); Canary lifecycle and the storage verdict (`releaserequest_preflight.go`); the decision combines capacity and storage; a PVC watch.
- **`cmd/main.go`**: the gate server on every replica, flags `--gate-bind-address` and `--gate-max-in-flight`, readiness check `gate`.
- **RBAC** (generated): added `releaserequests` create; PVC, PV and StorageClass read; Flagger `canaries` get. Still no write on any workload, PVC, PV, StorageClass or VolumeAttachment (C25 verifies).
- **CI**: `.github/workflows/kind-e2e.yml` with `tests/kind/` scenarios: GitHub-hosted runner only, one job at a time (`concurrency: kind-e2e`), 30-minute timeout, read-only token, evidence uploaded as an artifact.

### Defects found and fixed during Phase D
1. **C25 expected the operator to be unable to create ReleaseRequests.** The gate needs that permission (D29); the test now expects it and still checks that request specs and status cannot be forged by release authors.
2. **S10 expectation.** After a storage change revokes an approval, the next reconcile re-queues the request with the storage reason (`SharedWritableVolume`). The test now asserts that final reason plus the `ApprovalRevoked` event, the same pattern as C13.
3. **S11 design.** With shared writable storage, Blue/Green always conflicts at promotion (R27), so the terminating-pod case was rebuilt around read-only sharing of an RWX volume.
4. **Lint** found 11 issues in new code (complexity of the storage evaluator, preallocation, unused parameters, formatting, a repeated constant). All were fixed in the code; no rule was relaxed.
5. **AT12b, found on Kind (run 3): a promoted release was reported as `Superseded`.** v5 was pushed seconds after v4 succeeded. The identity check ran before the Canary completion check, so v4's request became `Superseded` although Flagger had promoted it. Accounting was correct (both outcomes release only through `ReleaseSafe`), but the reported outcome was wrong. The fix: when CapacityOps sees the Canary `Promoting` or `Finalising` while this revision is live, it sets the new `Promoted` condition; a later revision then ends the request as `Completed` (or `Failed` if Flagger failed the promotion). Envtest spec AT12b reproduces the sequence; Kind check K05.6 confirms it.
6. **Kind finding, not a code defect: the `rollback` hook cannot stop a mid-rollout revision that does not fit (D36, R30).** See "Mid-rollout revisions" below.
7. **Kind test-script defects** (runs 1 and 2): the zero reservation count is omitted from status; a timed-out wait aborted the script; waits evaluated their condition only once. All fixed; the operator was not involved.

### Mid-rollout revisions: what Kind showed (D36)
The Phase 1 plan (D11, R5) assumed that the `rollback` hook could abort any mid-rollout revision CapacityOps refuses. On a real cluster this holds only in part:
- **A revision that fits capacity but is refused** (K06b: it adds a writable mount of a claim an unmanaged pod already writes). Green becomes ready, Flagger calls the hook, CapacityOps answers 200 with `SharedWritableVolume`, and Flagger aborts within one interval (19 s from the push). The primary is untouched.
- **A revision that does not fit the quota** (K06a: 1 CPU per pod). The target Deployment starts rolling by itself (E7); one pod is created and the rest are refused by quota (`FailedCreate`). Flagger returns early at its canary readiness check every interval and **never calls the hook**: zero rollback calls reached CapacityOps in the 70 s window. Flagger failed the rollout only when the Deployment reported `ProgressDeadlineExceeded` (60 s deadline in the test; the Kubernetes default is 600 s). Green was then scaled to 0, the superseded v6 reservation stayed counted while its pods ran and was released afterwards, and the primary was untouched.
- This matches the Flagger v1.45.0 source (`pkg/controller/scheduler.go` lines 354–378, `pkg/canary/deployment_ready.go`).
- Consequence: without write access (which the operator must not have), CapacityOps cannot stop that partial Green. It reports it, and managed targets must set a short `spec.progressDeadlineSeconds`. Refusing the template change at admission is Phase E work.

## Phase D test results (executed 2026-12-13)

Local runs used envtest only (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`, macOS arm64, k8s 1.37.0 binaries). No local Docker, Kind or existing cluster was used. Kind ran only in GitHub Actions on GitHub-hosted runners, as approved.

| Test | Command | Result |
|---|---|---|
| Whole envtest suite (CRD validation, 32 admission parity cases, 38 Phase C specs, 15 Phase D specs, isolation checks) | `go test -v ./internal/...` | **PASS, 127 of 127 specs** |
| Phase D specs only, race detector, repeated | 5 × `go test -race -v ./internal/controller/ -ginkgo.focus "Phase D"` (random seeds) | **PASS 5/5** (15 specs each), 0 data races; also 5/5 before the AT12b fix |
| Storage engine unit tests | `go test -v ./internal/storage/` | PASS (35 runs including subtests) |
| Gate unit tests | `go test -v ./internal/integrations/flagger/` | PASS (11 runs) |
| Engine and ledger unit tests | `go test ./internal/capacity/ ./internal/reservation/` | PASS |
| Lab guard | `make test` → `test-lab` | PASS, 57 checks |
| Full suite | `make test` | PASS |
| Race detector, whole suite | `make test-race` | PASS, no races |
| Lint | `make lint` | PASS, 0 issues; no rule relaxed |
| Build | `make build` | PASS |
| Manifests | `make manifests generate`; `bin/kustomize build config/default` | PASS; renders the `capacityops-gate` ClusterIP Service (80 → `gate`/8090) |
| CI on `feature/phase-d` | GitHub Actions Tests and Lint | PASS on every push (Tests and Lint), including the final commit `87e1c91` (runs 49127855908, 49127855943) |
| Kind scenarios | GitHub Actions `Kind e2e` (one job, 30-minute limit, GitHub-hosted) | **PASS, 44 of 44 checks** on the final commit (run 49127855968, 15 min, scenarios 677 s); history below |

**Coverage** (all `internal` tests counted together, `-coverpkg=./internal/...`): `internal/capacity` 97.0%, `internal/controller` 83.4%, `internal/integrations/flagger` 78.0%, `internal/reservation` 82.9%, `internal/storage` 86.0%, **total 87.6%**. From each package's own tests (`make test`): capacity 96.3%, controller 83.7%, flagger 45.7%, reservation 15.9%, storage 84.6%; the flagger and reservation code is exercised mostly by the controller's envtest specs. `cmd` and `api` have no tests.

### Phase D envtest specs (real kube-apiserver, Flagger v1.45.0 Canary CRD)

| Spec | What it checks | Result |
|---|---|---|
| AT19 | without the Canary CRD: direct requests work; Flagger requests wait (`FlaggerNotInstalled`); the gate answers 503 | PASS |
| AT12, R18 | gated approval, claim at `Progressing` before any Green pod, promoted primary pods offset the reservation, `Completed`/`CanarySucceeded`, entry released | PASS |
| AT12b | a revision pushed right after the promotion: the promoted request stays `Completed` | PASS (added after Kind run 3) |
| AT13 | failed rollout: `Failed`/`CanaryFailed`; reservation held until Green's pods are gone (E10) | PASS |
| AT16, D11 | a mid-rollout revision supersedes the old request; the rollback hook answers 200 for an unauthorized revision in enforce mode and 409 in audit mode; production untouched | PASS (handler logic; on a real cluster Flagger reaches the hook only once Green is ready, D36) |
| E14b, T14, T15 | `confirm-promotion` holds a promotion that no longer fits, keeps the reservation, resumes when capacity returns | PASS |
| AT10, T25 | 12 concurrent gate calls through two handlers (two operator replicas) | PASS: one request, one reservation |
| crash recovery | a lost HTTP answer, and a crash after the request is created, are answered again without a duplicate | PASS |
| authorization boundary | a request pre-created under the gate's name with another spec is refused (403); an expired approval gets a new request (`-r2`) | PASS |
| S02, S13 | capacity fits, but Blue and Green would write one RWO volume: gate holds, Green stays at 0, decision `Unsafe` | PASS |
| S12 | audit mode reports the storage conflict (`StorageRisk` event) and lets the rollout through without a reservation | PASS |
| S08, S06 | a StatefulSet pod's claim and another namespace's claim on the same CSI volume handle are found | PASS |
| S09 | a missing claim makes storage `Unknown`; enforce mode holds | PASS |
| S10 | a new writer of shared storage revokes an unclaimed approval (`ApprovalRevoked`) but only holds the promotion of a running rollout | PASS |
| S11 | a terminating pod still writing the volume blocks read-only sharing until it is gone | PASS |

C25 (RBAC, Phase C) was extended: the operator can create ReleaseRequests and read PVCs, PVs and StorageClasses, and is refused updating or deleting PVCs, creating PVs, StorageClasses or VolumeAttachments, and scaling or deleting StatefulSets and their pods. PASS.

### Kind scenarios in GitHub Actions (real Flagger 1.45.0, real controllers and quota)

The job builds the operator image, creates a dedicated one-node cluster `capacityops-test-e2e` (kindest/node v1.34.0, pinned digest) with its own kubeconfig, installs Flagger from the checksum-verified chart and CapacityOps from `config/default`, and runs `tests/kind/run.sh`. Evidence (snapshots of Canary, ReleaseRequests, Deployments, ReplicaSets, pods, quota, policies and events at each step, plus operator and Flagger logs) is uploaded as the `kind-e2e-evidence` artifact (kept 14 days).

| Run | Commit | Result | Notes |
|---|---|---|---|
| 1 (49120760559) | `f473b27` | FAIL after 4 checks | test-script defect: zero reservation count omitted from status; the script aborted on a timed-out wait |
| 2 (49121678935) | `3875d1a` | 33/37 PASS | K06 (mid-rollout revision) failed: Flagger never called the rollback hook (D36); waits evaluated once |
| 3 (49124786217) | `5b358d5` | **43/43 PASS**, 14.5 min (scenarios 679 s) | K06 split into K06a/K06b; showed v4 reported `Superseded` after its promotion (AT12b) |
| 4 (49127855968) | `87e1c91` | **44/44 PASS**, 15 min (scenarios 677 s) | final code: AT12b fix, check K05.6 added |
| 5 (49129638036) | `491ac82` | **44/44 PASS** | docs commit; same code |
| 6 (49133355275) | `484d716` | gate **44/44 PASS**; HPA experiment 7/9 | closure: HPA experiment miscalibrated (baseline not starved; raised quota below the demand CapacityOps required). Operator unchanged |
| 7 (49137342338) | `d512ee1` | gate **44/44 PASS**; HPA experiment **9/9 PASS** | closure: recalibrated HPA experiment ([closure report §4](docs/phase-d-closure.md#4-production-hpa-experiment-flagger-alone-versus-flagger-with-capacityops)) |

The 44 checks are **assertions within 9 scenarios** (K01–K08), plus 9 assertions in the HPA experiment; they are not 44 scenarios. Scenario-level results, the D1–D36 traceability, the ledger benchmark (1/10/50/100/256 entries) and Flagger's recovery after `ProgressDeadlineExceeded` are in the [Phase D closure report](docs/phase-d-closure.md).

Checks of the final run:

| Check | What | Result |
|---|---|---|
| K01.1 | T01: gate creates one ReleaseRequest and approves v2 | PASS |
| K01.2 | T01/AT12: Flagger promotes v2 (Canary Succeeded) | PASS |
| K01.3 | T01: primary runs v2 | PASS |
| K01.4 | AT12: ReleaseRequest Completed (CanarySucceeded) | PASS |
| K01.5 | AT12/E10: reservation released after completion | PASS |
| K01.6 | AT10: one ReleaseRequest for one revision despite repeated gate calls | PASS |
| K02.1 | T02/AT2: v3 queued in enforce mode | PASS |
| K02.2 | AT2: decision reason visible (InsufficientQuota) | PASS |
| K02.3 | T04/Exp B: Green stays at 0 replicas | PASS |
| K02.4 | T04/Exp B: no Green pod exists | PASS |
| K02.5 | Exp B: no quota-rejected pod creation | PASS |
| K02.6 | Exp B: Flagger reports it is waiting for approval | PASS |
| K02.7 | Exp B: primary still serves v2 | PASS |
| K03.1 | AT11/Exp C: queued v3 approved after the quota increase | PASS |
| K03.2 | Exp C: Flagger promotes v3 | PASS |
| K03.3 | Exp C/E10: reservation released after promotion | PASS |
| K04.1 | T14/E14b: promotion held while the primary surge does not fit | PASS |
| K04.2 | T14: primary not updated while held | PASS |
| K04.3 | E14b: the reservation is kept while held | PASS |
| K04.4 | T14: promotion proceeds after the quota is restored | PASS |
| K05.1 | T11/AT13: Flagger rolls back the failing v5 | PASS |
| K05.2 | AT13: primary still serves v4 | PASS |
| K05.3 | AT13: ReleaseRequest Failed (CanaryFailed) | PASS |
| K05.4 | AT13/E10: reservation released once Green is gone | PASS |
| K05.5 | AT13: Green scaled to 0 | PASS |
| K05.6 | AT12: v2, v3 and v4 all report Completed, although v5 followed v4 within seconds | PASS |
| K06a.1 | T13: Flagger fails the stuck v7 after the Deployment progress deadline | PASS |
| K06a.2 | D11: primary untouched (still v4) | PASS |
| K06a.3 | T13: the target's own partial rollout hit quota (FailedCreate); the gate is not asked | PASS |
| K06a.4 | T13: the v6 request is superseded by the mid-rollout revision | PASS |
| K06a.5 | T13: Green scaled to 0 after the failure | PASS |
| K06a.6 | E10: the v6 reservation is held while its pods run, then released | PASS |
| K06b.1 | AT16: Flagger aborts v9 because the rollback hook answered 200 | PASS |
| K06b.2 | D11: primary untouched (still v4) | PASS |
| K06b.3 | AT16: the v9 request records the storage refusal | PASS |
| K06b.4 | AT16: Green scaled to 0 after the abort | PASS |
| K06b.5 | AT16: no reservation left behind | PASS |
| K07.1 | S02/S13: release queued for shared writable RWO storage | PASS |
| K07.2 | S13: decision Unsafe (capacity fits) | PASS |
| K07.3 | S02: no Green pod mounts the claim | PASS |
| K07.4 | S02: storage evidence names the claim | PASS |
| K08.1 | S12: audit mode lets Flagger promote | PASS |
| K08.2 | S12: the storage risk is reported as an Event | PASS |
| K08.3 | S12: audit request records the storage conflict | PASS |

### Traceability after Phase D

"Controller" means envtest (real API server and admission, simulated controller-manager). "Kind" means the GitHub Actions scenarios with real Flagger, controllers and quota.

| Original # | Requirement | Phase D evidence | Status |
|---|---|---|---|
| 1 | Sufficient quota | AT1/AT18; Kind K01 | **PASS (controller, Kind)** |
| 2 | Insufficient CPU | AT2; Kind K02 | **PASS (controller, Kind)** |
| 3 | Insufficient memory | C17 | PASS (controller) |
| 4 | Pod count exhausted | AT4 | PASS (controller) |
| 5 | No ResourceQuota | AT5; Kind storage namespaces have no quota (K07, K08) | PASS (controller, Kind) |
| 6 | Multiple ResourceQuotas | C18 | PASS (controller) |
| 7 | Green fits, HPA headroom does not | AT7/AT8; Kind HPA experiment (closure §4) | PASS (controller); **PASS (Kind, real HPA and load, run 49137342338)** |
| 8 | Green fits, promotion does not | AT7/AT8; E14b; Kind K04 (promotion held, then resumed) | **PASS (controller, Kind)** |
| 9 | Concurrent requests | C01, C02, T25; AT10 (12 concurrent gate calls) | PASS (controller) |
| 10 | Duplicate webhook requests | AT10; Kind K01.6 (one request despite repeated gate calls) | **PASS (controller, Kind)** |
| 11 | Quota increase | C10; Kind K03 (Experiment C) | **PASS (controller, Kind)** |
| 12 | Successful rollout | AT12, AT12b; Kind K01, K03, K04, K05.6 | **PASS (controller, Kind)** |
| 13 | Failed rollout and rollback | AT13; Kind K05 | **PASS (controller, Kind)** |
| 14 | Restart recovery | C05, C06; Phase D crash-recovery spec | PASS (controller); operator restart not exercised on Kind |
| 15 | Approval expiration | C08, C09; Phase D authorization spec (`-r2`) | PASS (controller) |
| 16 | Superseded revision | C11; AT16; Kind K06a.4 | **PASS (controller, Kind)** |
| 17 | Audit mode | C15; S12; Kind K08 | **PASS (controller, Kind)** |
| 18 | Enforcement mode | AT1/AT18, C16; Kind K02, K07 | **PASS (controller, Kind)** |
| 19 | Without Flagger | AT19 (gate and controller without the Canary CRD) | **PASS (controller)** |
| 20 | Unmanaged workload after approval | C14 (detected, not prevented); Kind K06b (unmanaged writer of a claim detected by the storage preflight) | PASS, detection only |
| 21 | Helm install and upgrade | — | NOT RUN (Phase E) |

| T# | Phase D evidence | Status |
|---|---|---|
| T01 | Kind K01 | **PASS (Kind)** |
| T02 | Kind K02; AT2 | **PASS (Kind, controller)** |
| T03 | C17 | PASS (controller) |
| T04 | Kind K02.3–K02.5: Green at 0 replicas, no Green pod, no `FailedCreate` while held | **PASS (Kind)** |
| T05, T06 | AT7/AT8, C13; Kind HPA experiment: Flagger alone starved production (3 of 5, 16 quota refusals, release failed); with CapacityOps production reached 5, 0 refusals | PASS (controller); **PASS (Kind)** |
| T07 | C01, C02, C21 | PASS (controller) |
| T08 | C13, C14; Kind K04 (quota cut after approval holds the promotion) | PASS (controller, Kind) |
| T09 | C06; crash-recovery spec | PASS (controller) |
| T10 | C08, C09 | PASS (controller) |
| T11 | AT13; Kind K05 | **PASS (controller, Kind)** |
| T12 | AT13: the reservation stays until Green's pods are gone (E10) | PASS (controller); a failed *promotion* (primary deadline) was not reproduced on Kind |
| T13 | Kind K06a, K06b; AT16 | **PARTIAL.** Aborted when the new revision's Green becomes ready (K06b). A new revision that does not fit stalls with a partial Green until the Deployment's progress deadline; the rollback hook is never called (K06a, D36, R30) |
| T14 | Blue/Green rollback needs no new pods; Kind K06a rolled back while the quota was exhausted by the partial Green | PASS (Kind) |
| T15 | C14; E14b/T15 spec | PASS (controller), detection only |
| T16 | C18 | PASS (controller) |
| T17 | capacity unit tests; S11 (terminating pod counted as a storage user) | unit and controller PASS; not on Kind |
| T18 | — | NOT RUN (Phase E) |
| T19 | design: no data-path dependency | NOT RUN (Phase E/F) |
| T20 | C15; Kind K08 | **PASS (controller, Kind)** |
| T21 | gate busy/unreachable answers 503 (unit `TestEndpoint`); Phase 1 E11 measured Flagger holding on an unreachable gate | partial (unit); admission webhook NOT RUN (Phase E) |
| T22 | engine and parity (Phase B) | PASS at engine level |
| T23 | — | NOT RUN (Phase G) |
| T24 | — | NOT RUN (Phase E) |
| T25 | T25; AT10 | **PASS (controller)** |

| S# | Evidence | Status |
|---|---|---|
| S01 | unit; AT12 (`NotApplicable`); every Kind podinfo request shows storage `NotApplicable` | PASS (unit, controller, Kind) |
| S02 | unit; envtest S02/S13; Kind K07 | **PASS (unit, controller, Kind)** |
| S03 | unit (RWOP needed twice; one RWOP pod is fine) | PASS (unit); Kind's local-path provisioner has no RWOP, NOT RUN on Kind |
| S04 | unit (shared writable RWX) | PASS (unit); no RWX provisioner on Kind, NOT RUN on Kind |
| S05 | unit (independent claims and volumes) | PASS (unit) |
| S06 | unit (different claims, same CSI handle, also across namespaces); envtest S08/S06 | PASS (unit, controller) |
| S07 | unit (RWX and ROX read-only sharing); envtest S11 (passes once the writer is gone) | PASS (unit, controller) |
| S08 | unit; envtest S08/S06 | PASS (unit, controller) |
| S09 | unit (claim or PV missing); envtest S09 | PASS (unit, controller) |
| S10 | unit (digest changes with storage facts); envtest S10 | PASS (unit, controller) |
| S11 | unit; envtest S11 (deletion held by a finalizer: envtest pods never terminate on their own) | PASS (unit, controller) |
| S12 | envtest S12; Kind K08 | **PASS (controller, Kind)** |
| S13 | envtest S02/S13; Kind K07.2 | **PASS (controller, Kind)** |
| S14 | unit (RWO and RWOP read by two pods) | PASS (unit) |

**API-level versus driver behaviour.** The storage checks evaluate the Kubernetes objects only. Kind showed the difference: in the audit scenario (K08), the local-path driver let Blue and Green pods on the single node mount the same RWO volume, and the rollout succeeded. Kubernetes enforces RWO per node, not per pod. The preflight is deliberately stricter: it treats a second writer of an RWO volume as a conflict wherever the pods run.

**Local resource impact.**
- Free memory was sampled every 5 s with `memory_pressure` while the bulk of the Phase D tests ran (283 samples): 36% at the start, **33% at the lowest**, 34% at the end. The later runs (AT12b fix, final regression, repeated race runs) were not sampled continuously; a reading afterwards showed 33% free.
- envtest used about 0.5–1 GB while running; no envtest process was left running.
- No local Docker container or Kind cluster was started. No existing cluster, kubeconfig, Docker setting, other project or the stopped lab container was touched. No cloud resources.
- GitHub Actions: four Kind runs, one at a time (`concurrency: kind-e2e`), each under 30 minutes, on GitHub-hosted runners, with a read-only token. Nothing was published to a registry.

## Phase D known limitations
- **Mid-rollout revisions that do not fit cannot be stopped (D36, R30).** Their partial Green holds quota until the target Deployment's progress deadline. Set a short `progressDeadlineSeconds`; Phase E admission can refuse the change.
- **Still logical reservations and no admission control.** Deployments without the Flagger webhooks, `kubectl scale`, unmanaged pods and a Canary whose webhooks were removed bypass CapacityOps (R17). Detection only.
- **Gate exposure (R23).** Plain HTTP on a ClusterIP Service; any in-cluster pod can call it until the Phase E NetworkPolicy. Callers cannot choose the revision or force an approval.
- **`rollback` fails open (R24)** when CapacityOps is down, by design.
- **Storage preflight** is API-level only (R28), costs one PVC list per namespace plus all PVs and StorageClasses per decision (R26), and blocks Blue/Green releases of workloads with shared writable claims (R27). It knows nothing about application data. StatefulSet pods are recognized as storage users; StatefulSet rollouts are not gated.
- **Audit-mode Flagger requests stay `Approved`** (reason `AuditMode`) after the rollout ends; their outcome is not tracked, because they have no ledger entry (D26). Reporting only.
- **`spec.revision` of gate-created requests is the first container's image**, a readable label only; revisions that change only configuration show the same label. The identity hash (`kubectl get rr -o wide`) tells them apart.
- **A request queued by a mid-rollout refusal** (for example K06b's v9) stays `Queued` until `queueTimeout`, because Flagger does not call the gate again for that revision.
- **HPA scenarios were not run on Kind** (no metrics-server in the CI job). HPA protection rests on envtest and engine tests.
- **Promoted-pod attribution** relies on Flagger creating a new primary ReplicaSet per promotion (true for v1.45.0, R25).
- Inherited from Phase C: R11 (mutating webhooks), R14 (`NextScaleUp` is one step), R15, R19–R22.

## Storage protection backlog (separate future phase)
Recorded in [architecture §11.6](docs/architecture.md#116-storage-protection-future-phase-recorded-by-the-phase-d-amendment): configurable application-managed compatibility policies, native StatefulSet rollout protection, storage admission enforcement, atomic storage reservations, VolumeAttachment lifecycle validation, CSI topology and zone restrictions, storage fencing, volume cloning and snapshot awareness, application-specific compatibility hooks, and GKE, EKS and OpenShift storage integration.

## Architectural changes in Phase D
- D29–D36 (architecture §9). The material ones:
  - D29: the operator gains `create` on ReleaseRequests (the gate creates them).
  - D33: the gate runs on every replica; correctness comes from the ledger CAS.
  - D36: narrows D11. The rollback lever covers only mid-rollout revisions whose Green becomes ready.
- The storage preflight is a separate pure package combined after the capacity check. It needed no ledger redesign and no write permission, so the scope-control stop condition of the storage amendment was not triggered.
- No new CRD. Two CRDs remain.

## Phase C: what was done

**What CapacityOps can and cannot do after Phase C.**

It can:
- approve, queue, revoke, expire, cancel and supersede directly submitted ReleaseRequests;
- record every approval as a reservation in an authoritative ledger written with compare-and-swap;
- keep competing CapacityOps-managed releases from double-booking quota;
- recover from a crash at any step.

It does **not**:
- gate Flagger (Phase D);
- enforce anything at admission (Phase E);
- hold real quota. A reservation is logical: unmanaged workloads can still consume the capacity, and CapacityOps only detects and reports that.

It therefore **does not protect production yet**.

### Ledger and API (`api/v1alpha1`, regenerated)
- **`CapacityPolicy.status`**:
  - `reservations` is the ledger: a list keyed by `id`, at most 256 entries, with the fields in [architecture §6.1](docs/architecture.md#61-ledger-d12).
  - Also new: `reservationCount`, `conflictingNamespaces`, and the conditions `LedgerHealthy` and `NamespaceConflict`.
  - Printer column `Reservations`.
- **`ReleaseRequest.status`**:
  - `queuePosition` is new;
  - the reservation mirror gains `id`, `policy`, `state`, `peak` and `expiresAt`;
  - new reason codes (architecture §4);
  - printer columns `Queue` and `Reservation` (wide).

### Code
- **`internal/reservation`** (new):
  - `ledger.go` (pure): entry lookup across policies, the authorization rule `Authorize`, `ReleaseSafe`, outstanding refresh, queue order and position.
  - `binding.go`: one-policy-per-namespace resolution, failing closed.
  - `snapshot.go`: uncached snapshot loading (pods before quotas) and rollout observation without the request.
  - `store.go`: `Apply` (one compare-and-swap per decision, finalizer first, size bound, binding check after the write), `ApplyAll` (batched sweep) and `Retry` (bounded, jittered, recomputes every attempt). Test hooks simulate crashes.
- **`internal/capacity`**:
  - `accounting.go`: `Peak`, `Outstanding`, `AttributablePods`.
  - The result now carries attributable pod counts.
  - New finding `CandidateBeyondPlan`.
- **`internal/controller`**:
  - The ReleaseRequest controller was rewritten: state machine, queue, expiry, revocation, conflict reporting, audit and enforce outcomes.
  - New CapacityPolicy controller: policy status and the orphan and deletion sweeper.
  - Watches on quotas, LimitRanges, HPAs, Deployments, Namespaces, policies and queue neighbours.
- **`cmd/main.go`**: wires the store (uncached reader, CAS writer), the event recorder and the real clock.
- **RBAC** (generated): see architecture §8.
  - Removed: `releaserequests` create, update, patch and delete, and `releaserequests/finalizers`.
  - Added: `capacitypolicies` update and `capacitypolicies/finalizers` update, for the ledger finalizer only; RuntimeClass read; `events.k8s.io` create and patch.
  - No write on any workload.

### Defects found and fixed during Phase C
1. **Unplanned Green growth cancelled the promotion reservation (C24).** The fix caps the pods that may offset a reservation at the planned count (`attributablePods`, D25) and adds `CandidateBeyondPlan`.
2. **Premature release (C13b).** A `Releasing` entry with a rollout still running was withdrawn when its policy was deleted. Such entries are now kept until `ReleaseSafe`.
3. **Illegal transition `Deploying → Requested`** after a deleted policy's entry was released. Such a request now completes if the rollout finished, otherwise it waits.
4. **The sweeper made one compare-and-swap per entry.** Sweeping a full ledger took 52 s. It is now batched (D28) and takes 11 s.
5. **The deleting policy refused entry updates**, so entries could not be marked `Releasing`. In-place updates are now allowed; new entries are still refused.
6. **Test issues:**
   - usage was double-charged, because envtest's real quota admission already charges pods;
   - the API server defaults `spec.replicas` to 1;
   - several scenario expectations were wrong and were corrected against the arithmetic, not loosened.

## Phase C test results (executed 2026-12-13, macOS arm64, envtest k8s 1.37.0)

No Kind cluster, no Docker container and no existing cluster was used. Every envtest run started its own etcd and kube-apiserver (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`) and stopped them afterwards. No GitHub Actions run, no push.

| Test | Command | Result |
|---|---|---|
| Whole envtest suite (CRD schema and CEL validation, 32 admission parity cases, 38 Phase C specs, Phase A isolation checks) | `go test ./internal/... -v` | **PASS, 112 of 112 specs** |
| Phase C specs only | `go test ./internal/controller/ -ginkgo.focus "Phase C"` | PASS, 38 of 38 |
| Concurrency specs repeated (C01, C02, C03, C04, C13b, C22, T25), with the race detector | shell loop of 10 × `go test -race -count=1 ./internal/controller/ -ginkgo.focus '…'` (random seeds) | **PASS 10/10**, 0 data races. That is 80 C01 iterations and 30 two-manager T25 iterations. |
| Engine unit tests | `go test ./internal/capacity/` | PASS (31 tests, 200 runs including subtests) |
| Ledger unit tests | `go test ./internal/reservation/` | PASS (8 tests, 26 runs) |
| State-machine unit tests | `go test ./internal/controller/ -run 'TestTransition\|TestSetPhase'` | PASS |
| Lab guard | `make test` → `test-lab` | PASS, 57 checks |
| Full suite | `make test` | PASS |
| Race detector, whole suite | `make test-race` | PASS, no races |
| Lint | `make lint` | PASS, 0 issues; 11 findings in new code were fixed, no rule relaxed |
| Build | `make build` | PASS |
| e2e (Kind) | `make test-e2e` | NOT RUN (Kind belongs in GitHub Actions, D19) |

**Coverage.**
- Per package from `make test`: `internal/capacity` 96.3%, `internal/controller` 81.4%, `internal/reservation` 19.5% from its own unit tests.
- With all `internal` tests counted together (`-coverpkg=./internal/...`): `internal/capacity` 97.0%, `internal/controller` 82.1%, `internal/reservation` 80.8%, total 88.4%.
- `cmd` and `api` have no tests.

**Local resource impact.**
- Memory was sampled every 5 s with `memory_pressure` during all Phase C work (446 samples). Free memory was 35% at the start, **32% at the lowest** and 44% at the end.
- envtest used about 0.5–1 GB while running and nothing afterwards; no envtest process was left running.
- No container, cluster, Docker setting, kubeconfig or other project was touched. The stopped lab container was left alone.

### Concurrency and recovery tests C01–C25 (envtest: real kube-apiserver and etcd)

| ID | Test | Result |
|---|---|---|
| C01 | two requests that each fit alone but not together; 2 clients, 24 concurrent reconciles, 8 iterations per run | PASS: exactly one entry and one authorization every time |
| C02 | 6 requests in 3 namespaces under one policy, all fit, 2 clients concurrently | PASS: 6 entries, no duplicates |
| C03 | 10 concurrent and 5 repeated reconciles of one request | PASS: one entry; repeated reconciles write nothing (resourceVersions unchanged) |
| C04 | a rival entry written just before the CAS (forced 409) | PASS: re-read, recomputed, request `Queued` |
| C05 | crash after the ledger write, before the status write | PASS: the next reconcile completes the status; no duplicate |
| C06 | restart with 3 active reservations | PASS: nothing rewritten; authorization re-derived |
| C07 | cancellation of an unused reservation, also with a crash in between | PASS |
| C08 | expiry of an unused reservation at `approvalTTL` (fake clock), also with a crash in between | PASS |
| C09 | an active reservation past its TTL | PASS: kept, still authorized |
| C10 | queued request approved after a quota increase; C10b: a raise only in `spec.hard` is not counted until synced | PASS |
| C10/C07 (watch) | same, driven only by watches in a real manager; cancelling the holder admits the next request | PASS |
| C11 | forged `Approved` status without an entry; newer revision | PASS: not authorized; `Superseded` |
| C12 | request recreated with the same name, new UID | PASS: new entry; the sweeper releases the old one |
| C13 | policy changes: stricter HPA protection, switch to audit | PASS: unclaimed entry revoked, active one kept with `CapacityConflict`, the old generation authorizes nothing |
| C13b | policy deleted with an active reservation | PASS: finalizer holds the ledger; released after the pods are gone; request `Completed` |
| C14 | unmanaged pods consume reserved capacity | PASS: unclaimed approval revoked, active one flagged; the API server still admits the unmanaged pods (logical reservation) |
| C15 | audit mode | PASS: reported, never a ledger entry or finalizer |
| C16 | `Unknown`/`Unsupported` (unsynced limit, `count/replicasets.apps`, missing target) in enforce mode | PASS: never approved |
| C17 | CPU fits, memory does not | PASS: `Queued`, memory limiting |
| C18 | two overlapping quotas | PASS: each checked, the tighter limits |
| C19 | two policies select one namespace; binding change between write and re-check | PASS: no reservation; entry withdrawn |
| C20, C20b | strict FIFO, head-of-line blocking, queue timeout, cancellation of the head | PASS |
| C21 | reserved versus consumed as pods appear | PASS: used + outstanding constant (1500m) |
| C22 | concurrent cancellation and approval | PASS: always `Cancelled`, no entry |
| C23 | ledger bound (257th entry refused by the schema), full ledger, sweep | PASS: `LedgerFull`; 577,549 bytes at 256 entries; orphans swept in one CAS |
| C24 | Green HPA grows beyond the plan | PASS: promotion stays reserved (500m), `CandidateBeyondPlan`, `CapacityConflict` |
| C25 | RBAC with the generated roles and impersonated users | PASS: the operator does its job with `manager-role` only, but cannot create, delete, update or scale workloads or write request specs; a release author cannot write status or read policies; a policy editor cannot write the ledger |
| T25 | two managers at once, no leader election, 3 competing requests, 3 iterations per run | PASS: exactly one entry and authorization; stable for 3 s |

### Original acceptance tests and T01–T25 after Phase C

"Controller" means the envtest Phase C specs, in which a real API server applies quota admission, and the tests simulate the controller-manager.

| Original # | Requirement | Phase C evidence | Status |
|---|---|---|---|
| 1 | Sufficient quota | AT1/AT18 spec | **PASS (controller)** |
| 2 | Insufficient CPU | AT2 spec | **PASS (controller)** |
| 3 | Insufficient memory | C17 | **PASS (controller)** |
| 4 | Pod count exhausted | AT4 spec | **PASS (controller)** |
| 5 | No ResourceQuota | AT5 spec | **PASS (controller)** |
| 6 | Multiple ResourceQuotas | C18 | **PASS (controller)** |
| 7 | Green fits, HPA headroom does not | AT7/AT8 spec | **PASS (controller)** |
| 8 | Green fits, promotion does not | AT7/AT8 spec | **PASS (controller)** |
| 9 | Concurrent requests | C01, C02, T25 | **PASS (controller)** |
| 10 | Duplicate webhook requests | C03 covers duplicate reconciles; the webhook does not exist | NOT RUN (D) |
| 11 | Quota increase | C10, C10b, watch test | **PASS (controller)** |
| 12 | Successful rollout | direct-request completion (C13b, sweeper test); no Flagger | NOT RUN with Flagger (D) |
| 13 | Failed rollout and rollback | release only after pods are gone; Flagger phases not mapped | NOT RUN (D) |
| 14 | Restart recovery | C05, C06 | **PASS (controller)** |
| 15 | Approval expiration | C08, C09 | **PASS (controller)** |
| 16 | Superseded revision | C11 | **PASS (controller, direct)**; Flagger path NOT RUN (D) |
| 17 | Audit mode | C15 | **PASS (controller)** |
| 18 | Enforcement mode | AT1/AT18, C16 | **PASS (controller)** |
| 19 | Without Flagger | every Phase C spec runs without the Flagger CRD | **PASS (controller)**; adapter discovery NOT RUN (D) |
| 20 | Unmanaged workload after approval | C14 (detected and reported; not prevented) | **PASS (controller), detection only** |
| 21 | Helm install and upgrade | — | NOT RUN (E) |

| T# | Phase C evidence | Status |
|---|---|---|
| T01 | — (needs Flagger) | NOT RUN (D) |
| T02, T03 | AT2, C17 | PASS (controller) |
| T04 | engine requires all Green pods; no gate yet | NOT RUN (D) |
| T05, T06 | AT7/AT8, C13 | PASS (controller) |
| T07 | C01, C02, C21 | PASS (controller) |
| T08 | C13, C14 | PASS (controller) |
| T09 | C06 | PASS (controller) |
| T10 | C08 (unclaimed), C09 (active never expires) | PASS (controller) |
| T11–T14 | — | NOT RUN (D) |
| T15 | C14 | PASS (controller), detection only |
| T16 | C18 | PASS (controller) |
| T17 | unit tests only (`ledger_test.go` terminating case); envtest pods never terminate | engine/unit PASS; BLOCKED in envtest |
| T18 | — | NOT RUN (E) |
| T19 | design: no data-path dependency | NOT RUN (E/F) |
| T20 | C15 | PASS (controller) |
| T21 | — | NOT RUN (E) |
| T22 | engine + parity (Phase B) | PASS at engine level |
| T23 | — | NOT RUN (G) |
| T24 | — | NOT RUN (E) |
| T25 | T25 spec (two managers) | **PASS (controller)** |

## Phase C known limitations
- **Logical reservations only.** Unmanaged pods, manual scaling and HPAs can consume reserved capacity. This is detected (C14) and never prevented (layers 3–4, Phase E).
- **Direct requests are advisory (R17).** Nothing stops a Deployment from rolling out without approval, after expiry or after cancellation. The Flagger gate (Phase D) is the first point of control.
- **BlueGreen promotion counts twice (R18).** Promoted primary pods stay reserved until Phase D can attribute them. Success and rollback cannot be told apart without Flagger (D27).
- **Ledger cost (R13, R22).**
  - A full ledger of 256 entries is 577,549 bytes, and every write rewrites it.
  - Sweeping 256 orphaned entries takes about 11 s in envtest, mostly one request lookup and one workload observation per entry.
  - Head-of-line blocking can last up to `queueTimeout`.
- **One policy per namespace.** Overlapping selectors are not refused at creation; they fail closed with `PolicyConflict` (R20). Quota shared across namespaces under different policies is outside the model (§6.10).
- **Inherited limits.**
  - Mutating admission webhooks are invisible (R11).
  - `NextScaleUp` protects one step (R14).
  - Pod-level resources and DRA claims are `Unsupported` (R15).
  - Clock skew affects unclaimed expiry (R19).
  - A stuck ledger finalizer needs manual removal (R21).
- **envtest is not a cluster.** Pod creation is charged by the real quota admission plugin. Pod deletion, quota release, Deployment status, scheduling and termination are simulated by the tests. None of this is real-cluster evidence.
- The race detector and repeated runs found no race or double booking. They do not prove distributed correctness; that rests on the protocol in architecture §6.4 and the API server's compare-and-swap.

## Phase B: what was done

**What CapacityOps can and cannot do after Phase B.** It has a verified calculation engine. It still has no reservation ledger, no release controller logic, no Flagger gate and no enforcement, so it **does not protect production yet**.

### CRD contract (`api/v1alpha1`, regenerated with `make manifests generate`)
- `CapacityPolicy`:
  - `hpaProtection` (`None | NextScaleUp | MaxReplicas | FixedReplicas | Percentage`, default `NextScaleUp`) replaces `hpaHeadroom`.
  - `promotion.reserve` (default true) replaces the obsolete `surge` block (review F-07).
  - New `resources.ephemeralStorage`.
  - CEL rules: `replicas` only with `FixedReplicas` and required there; `percentage` only with `Percentage` and required there; `queueTimeout` ≥ 1s; `approvalTTL` between 1s and 24h; `maxConcurrentRollouts` ≤ 100.
- `ReleaseRequest` spec:
  - Every field is immutable after creation (CEL), except `cancel`, which can only go from false to true.
  - `revision` is now an optional label; the identity is computed.
  - New `expectedIdentity` (`sha256:<64 hex>`).
  - `replicas` maximum is 10000.
  - `source: Flagger` requires `flagger.canaryName`; the Flagger checksum is informational only.
- `ReleaseRequest` status:
  - `green`, `estimatedSurge` and `quotas` are replaced by `reasonCode`, `identity` (`revision`, `demandDigest`), `candidateReplicas`, `candidatePodCharge`, `stages[]`, `constraints[]` (per domain and resource: status, hard, used, reserved, headroom, required, remaining), `limitingConstraint` and `findings[]`.
  - New condition type `ReservationReleased`.
  - Printer columns `Identity` and `Limit` (wide).

### Capacity engine (`internal/capacity`, new, pure)
- `Evaluate(Input) Result` over a normalized snapshot. Formulas are in [architecture §5](docs/architecture.md#5-capacity-calculation-implemented-in-phase-b-internalcapacity).
- **Per-pod charge**, mirroring kube-apiserver v1.37 admission:
  - pod defaulting, LimitRange defaults and validation, RuntimeClass overhead;
  - sidecar-aware aggregation;
  - all quota resource names, including ephemeral storage, hugepages and extended resources.
- **Stages**: Candidate, Validation, Promotion, Rollback and Cleanup for BlueGreen; Promotion, Rollback and Cleanup for RollingUpdate. Green is sized at its actual starting replica count.
- **HPA protection**: all five modes, using the HPA controller's exact scale-up formulas. It respects `behavior`, `selectPolicy` (`Max`/`Min`/`Disabled`), `minReplicas` and `maxReplicas`.
- **Constraint domains**: platform-neutral (a domain may cover several namespaces). Overlapping domains are evaluated independently, never summed. Supported scopes: `Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass` (`In`/`NotIn`/`Exists`/`DoesNotExist`) and `CrossNamespacePodAffinity`. Anything else is `Unsupported`.
- **Structured, deterministic result**:
  - decision, reason code and message;
  - per-domain and per-resource numbers;
  - limiting constraint, available capacity and protected headroom;
  - stage demand;
  - findings: invalid input, unsupported items and stated assumptions. Every result says that an approval is about quota, not scheduling.
- **Fail closed**: invalid or incomplete input gives `Unknown`. Unsynced quota limits and missing usage give `Unknown`. Unmodeled scopes or resources, pod-level resources, DRA claims and conflicting LimitRange defaults give `Unsupported`. Pods admission would refuse give `Unsupported / AdmissionWouldReject`.
- **Release identity** (`RevisionIdentity`) and a separate demand digest.
- **Converters** without API calls: `FromResourceQuota`, `FromHPA`, `RuntimeClassOverheads`, `FlaggerStartReplicas` (measured Flagger rule), `PolicyFromSpec`. Also `PodCharged` and `CountsAsConsumed` for terminating pods.

### Defects found and fixed during Phase B
- A CEL rule referenced `self.mode` on a defaulted empty object, so the CRD failed to install. It now guards with `has()`.
- A prototype cache in the engine was impure and racy. It was replaced by explicit parameters.
- `FromResourceQuota` claimed that a limit only in `spec.hard` makes admission refuse pods. The v1.37 source and an envtest case show admission ignores such a limit until it is synced. The engine still answers `Unknown` (fail closed), with a corrected explanation.
- One HPA test expectation was wrong (10 × 1.1 is exactly 11 in float64). It was replaced with a real float case (25 × 1.12 → 29, where exact arithmetic gives 28), which the engine matches.
- A duplicated "admission would reject" phrase in rejection messages was fixed and is covered by a test.

## Phase B test results (executed 2026-12-13, macOS arm64, envtest k8s 1.37.0)

No Kind cluster, no Docker container and no existing cluster was used. Every envtest run started its own local etcd and kube-apiserver (`USE_EXISTING_CLUSTER=false KUBECONFIG=/dev/null`) and stopped them afterwards.

| Test | Command | Result |
|---|---|---|
| Engine unit tests (31 tests, 199 cases incl. subtests) | `go test ./internal/capacity/` | PASS |
| CRD schema, defaults, CEL validation, immutability | `make test` (envtest) | PASS |
| Quota admission parity: 32 cases against the real admission chain | `make test` (envtest, `quota_parity_test.go`) | PASS |
| Whole envtest suite | `go test ./internal/controller/ -ginkgo.v` | PASS, 75 of 75 specs |
| Lab guard | `make test` → `test-lab` | PASS, 57 checks |
| Full suite | `make test` | PASS |
| Race detector | `make test-race` | PASS, no races |
| Lint (custom golangci-lint with logcheck) | `make lint` | PASS, 0 issues |
| Build | `make build` | PASS |
| e2e (Kind) | `make test-e2e` | NOT RUN (needs Kind; moved to GitHub Actions, D19) |

**Parity cases** (engine approvals = pods admission admits, same refusal category, same per-pod usage delta):
- **Quota dimensions**: CPU requests; the exact boundary; existing usage; zero available; memory requests and limits; CPU limits; ephemeral-storage requests and limits; plain `cpu`/`memory` names; `pods`; `count/pods`.
- **Overlapping quotas**: overlapping on the same resource, and on different resources.
- **Pod charge**: sidecar and init aggregation; RuntimeClass overhead; extended resource; hugepages.
- **LimitRange**: `defaultRequest`/`default`; `max` as default; a limit-only container.
- **Refusals**: `must specify`; LimitRange `max`; limit/request ratio; missing RuntimeClass; quota status without usage.
- **Scopes**: PriorityClass scope, pod outside and inside it; BestEffort scope with burstable and best-effort pods; `Terminating`/`NotTerminating`; `CrossNamespacePodAffinity`.
- **Intended difference**: one case documents that the engine is stricter than admission for a limit not yet synced to `status.hard`.

**What envtest cannot verify:** there is no kube-controller-manager and no scheduler.
- Quota status is written by the tests. A sync quota makes sure admission's informer has seen it.
- Usage is never released after deletion.
- Pods never terminate and are never scheduled.

So terminating-pod accounting, the Deployment, ReplicaSet and HPA controllers, and node scheduling are covered only by unit tests against the cited v1.37 source and by the Phase 1 Kind measurements. They are **not** verified real-cluster behaviour of CapacityOps.

**Coverage** (`make test`, `cover.out`): `internal/capacity` 96.4%, `internal/controller` 66.7%, `tests/utils` 28.5%, total 60.4% (`cmd` and `api` have no tests). The lowest engine functions are message helpers (`firstAdmissionReason` 42.9%) and LimitRange min/max helpers (62.5–75%); the decision paths themselves are covered.

**Local resource impact.** Memory was sampled every 3s with `memory_pressure` during every envtest run (53 samples): free memory was 35% before and **33% at the lowest**. envtest uses about 0.5–1 GB while it runs and nothing afterwards. No containers, clusters or Docker settings were touched, and no envtest processes were left running.

## Acceptance-test traceability (after Phase B; superseded by the Phase C tables above)

"Engine" means the engine unit tests; "parity" means the envtest admission comparison. A requirement passes **fully** only when its end-to-end behaviour runs through the operator, and none does yet.

| Original # | Requirement | Engine / parity | End to end | Phase |
|---|---|---|---|---|
| 1 | Sufficient quota | PASS / PASS | NOT RUN | C |
| 2 | Insufficient CPU | PASS / PASS | NOT RUN | C |
| 3 | Insufficient memory | PASS / PASS | NOT RUN | C |
| 4 | Pod count exhausted | PASS / PASS | NOT RUN | C |
| 5 | No ResourceQuota | PASS / — | NOT RUN | C |
| 6 | Multiple ResourceQuotas | PASS / PASS | NOT RUN | C |
| 7 | Green fits, HPA headroom does not | PASS / — | NOT RUN | C |
| 8 | Green fits, promotion does not | PASS / — | NOT RUN | C |
| 9 | Concurrent requests | engine counts reservations: PASS; ledger CAS NOT RUN | NOT RUN | C |
| 10 | Duplicate webhook requests | identity determinism PASS | NOT RUN | D |
| 11 | Quota increase | `min(spec, status)` handling PASS | NOT RUN | C |
| 12 | Successful rollout | — | NOT RUN | D |
| 13 | Failed rollout and rollback | rollback and cleanup stage demand PASS | NOT RUN | D |
| 14 | Restart recovery | — | NOT RUN | C |
| 15 | Approval expiration | `approvalTTL` validation PASS | NOT RUN | C |
| 16 | Superseded revision | identity changes PASS | NOT RUN | C/D |
| 17 | Audit mode | default `audit` PASS | NOT RUN | C |
| 18 | Enforcement mode | — | NOT RUN | C |
| 19 | Without Flagger | engine has no Flagger dependency; direct RR validation PASS | NOT RUN | C |
| 20 | Unmanaged workload after approval | — | NOT RUN | C/E |
| 21 | Helm install and upgrade | — | NOT RUN | E |

| T# | Scenario | Phase B evidence | Status |
|---|---|---|---|
| T01 | Successful Blue/Green | engine `Fits` with full stage demand | engine PASS; scenario NOT RUN (D) |
| T02 | Insufficient CPU | engine + parity | PASS at engine level; scenario NOT RUN (D) |
| T03 | Insufficient memory | engine + parity | PASS at engine level; scenario NOT RUN (D) |
| T04 | Partial Green | engine requires all `N_g` pods before approval | engine PASS; prevention NOT RUN (D) |
| T05 | HPA scales during Green | headroom per protection mode | engine PASS; NOT RUN (D) |
| T06 | HPA starvation by quota | headroom makes the release `Insufficient` | engine PASS; NOT RUN (D) |
| T07 | Two concurrent deployments | reservations reduce capacity | engine PASS; ledger NOT RUN (C) |
| T08 | Capacity changes after approval | — | NOT RUN (C/D) |
| T09 | Restart with active reservations | — | NOT RUN (C) |
| T10 | Reservation expiry mid-deployment | — | NOT RUN (C) |
| T11 | Failed Flagger promotion | rollback and cleanup stages | engine PASS; NOT RUN (D) |
| T12 | Failed promotion leaves Green | cleanup stage holds `G + S` | engine PASS; NOT RUN (D) |
| T13 | New commit during deployment | identity changes with any template change | engine PASS; NOT RUN (D) |
| T14 | Rollback with insufficient capacity | rollback stage is reserved | engine PASS; NOT RUN (D) |
| T15 | Unrelated workload uses reserved capacity | — | NOT RUN (C/E) |
| T16 | Overlapping quotas | engine + parity | PASS at engine level |
| T17 | Terminating pods | `PodCharged` / `CountsAsConsumed` unit tests | engine PASS; envtest BLOCKED (pods never terminate); NOT RUN on a cluster |
| T18 | Deployment outside Flagger | RollingUpdate stage model | engine PASS; detection NOT RUN (E) |
| T19 | Operator down during HPA scaling | — | NOT RUN (E/F) |
| T20 | Audit mode does not interfere | — | NOT RUN (C) |
| T21 | Admission webhook unavailable | — | NOT RUN (E) |
| T22 | LimitRange defaults | engine + parity | PASS at engine level |
| T23 | Quota fits, no node | every result says quota ≠ scheduling | engine PASS; NOT RUN (G) |
| T24 | Production recovery during reservation | — | NOT RUN (E) |
| T25 | Concurrent reservations across replicas | — | NOT RUN (C) |

## Phase B known limitations
- *(Resolved in Phase C: the ledger, controller decisions, queue and expiry now exist. The Flagger gate and enforcement still do not.)*
- Mutating admission webhooks that change pod resources are not detectable (assumption in every result).
- `NextScaleUp` protects one HPA step. Green HPA growth during analysis is not reserved. Both are stated in results.
- Pod-level resources, DRA claims, explicit pod overhead and conflicting LimitRange defaults are `Unsupported`.
- Object-count quotas other than pods are assumed not to be created by a release; `count/replicasets.apps` is `Unsupported`.
- The scaffolded `tests/e2e` still only checks the metrics endpoint.
- Breaking CRD change within `v1alpha1` (fields renamed or removed). No cluster has these CRDs installed, so no migration is needed.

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
- Phases A and B approved; Phase C authorized (envtest only, local commit, no push).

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
See architecture §10 (R1–R22; R17–R22 are new in Phase C). Also:
- Memory, limits, pod count, ephemeral storage, scoped and multiple quotas are now compared with real admission in envtest (Phase B), but not yet exercised through a rollout on a cluster.
- `trackedConfigs`-driven releases not exercised.
- Kind node is Kubernetes 1.34; client libraries are 0.37. No problem seen, but no operator ran yet.
- Quota scopes the engine models are evaluated (D16); other scopes are `Unsupported`. Mutating webhooks that change resources are undetectable.
- The scaffolded `tests/e2e` is guarded (Phase A) but still only checks the metrics endpoint; rewrite it in Phase D/E before relying on it.

## Architectural deviations from the brief
- None in scope. The calculation and identity rules written in Phase 0 were wrong in places and are corrected (above).
- Phase C refinements to the approved design, all within D12–D20: one-policy-per-namespace enforced by protocol (D21); an entry state model with `Reserved`/`Active`/`Releasing` (D22, replacing `Active`/`Releasing`); no finalizer on ReleaseRequests (D23); attributable pods (D25); a batched sweep (D28). The ledger stays in `CapacityPolicy.status` with two CRDs, as approved.
- Phase D: the brief's "verify that CapacityOps prevents additional Green replica scale-up" holds for the initial gate (Experiment B, Kind K02). For a revision pushed **during** a rollout it holds only when the new Green becomes ready (D36): Flagger v1.45.0 does not call any webhook while the target is stuck rolling out, so a non-fitting mid-rollout revision creates a partial Green until the Deployment's progress deadline. This is a measured limit of the Flagger integration, not a design choice.

## Commits
- `a63cd18` Phase 0: scaffold operator, CRD contract and architecture
- `3094768` docs: record Phase 0 CI results
- `69fd79a` Phase 1: Kind lab and measurements (CI: Tests run 48200416505 and Lint run 48200416469, both success)
- `d7d513b` docs: record Phase 1 CI results
- `b36f5ad` Phase A: test-safety fixes, approved decisions, sanitized review (local, **not pushed**)
- `d01dab6` Phase B: CRD contract corrections and pure capacity engine (local, **not pushed**)
- `821eb6d` Phase C: reservation ledger, release controller and crash recovery
- `94bfcda` docs: record Phase C commit hash
- Phase A–C commits (`b36f5ad`..`94bfcda`) were pushed to `main` on 2026-12-13 after a secrets and integrity check (`git fsck`, content scan); CI Tests and Lint passed on `main`.
- Phase D, on branch `feature/phase-d` only (not merged):
  - `f473b27` flagger: confirm-rollout gate, Canary lifecycle and storage preflight
  - `3875d1a` tests/kind: treat a zero reservation count as 0; make waits non-fatal
  - `5b358d5` tests/kind: measure mid-rollout revisions in both cases; fix static waits
  - `87e1c91` controller: keep a promoted release Completed when a new revision follows
  - plus the commit that records these results
- Phase D closure: `3c26047` (closure report), `d512ee1` (HPA calibration); merged to `main` through PR #1 (merge commit `6633f85`) after its CI passed.
- Phase E, on branch `feature/phase-e` only (not merged):
  - `7c16c3e` controller: revision-lock confirmation, gate caller verification, break-glass status and audit lifecycle
  - `1531739` chart: Helm chart with admission policies, NetworkPolicy, PDB and HA defaults; pinned multi-arch Dockerfile
  - `c4e2779` tests/kind: Phase E suites on GitHub Actions
  - `be3f823` docs: Phase E design record, decisions D37–D43, risks R31–R37
  - `be2c19e` deps: Go 1.27.5 and patched x/net, grpc, otel, x/text
  - `80a58c4`, `78d0b40`, `0e81ec6`, `9bd2c4e`, `2cb1fb3`, `92c9ab5` tests/kind: test fixes and the R38 measurement
  - `e1df7a7` flagger: refuse a replayed confirm-rollout for the revision Flagger just promoted
  - `56581b9` controller: end a Flagger request whose revision Flagger abandoned before it started
  - plus the commit that records these results

## Rollback (non-destructive)
- **Phase E is only on `feature/phase-e`.** Not merging it leaves `main` at Phase D. Nothing to undo on `main`.
- **Undo single Phase E commits on the branch, keeping history:** `git revert <hash>` (newest first). Do not force-push.
- **If Phase E is merged later and must be undone:** `git revert -m 1 <merge commit>` on `main`.
- **Inspect Phase D without changing anything:** `git worktree add ../capacityops-phase-d 6633f85`.
- **On a cluster:** `helm upgrade capacityops charts/capacityops --reuse-values --set admission.enabled=false` removes every admission policy at once and leaves the operator running; `helm rollback capacityops <revision>` returns to an earlier chart release; `helm uninstall` removes policies and bindings but keeps CRDs, policies, requests and ledgers (safe uninstall procedure: [phase-e.md §8](docs/phase-e.md#8-helm-chart)). Removing the CapacityOps webhooks from a Canary returns it to Flagger-only behaviour (the `require-gate` policy must be disabled or the namespace switched to audit first).
- Delete CapacityPolicies **before** uninstalling the operator, or the ledger finalizer will hold them (R21).

## Next phase
Phase F: observability and full regression (plan above). Not started; needs owner approval, and a decision on merging `feature/phase-e` into `main`.
