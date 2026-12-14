# Engineering overview

A walkthrough of how CapacityOps was designed, for engineers and technical reviewers. It covers the problem, the decisions that shaped the design, the alternatives that were rejected, and what went wrong along the way. It describes **v1.0.0-alpha.1**; work that exists only on the development branch is labelled as unreleased.

**How it was built.** CapacityOps is AI-assisted engineering. Arik Lerner defined the problem and the requirements, split the work into reviewed phases with explicit entry and exit criteria, and made the architectural decisions recorded as owner decisions (for example D10–D17: audit mode without a webhook, the authoritative ledger, two CRDs, HPA protection policies, no placeholder pods). He also reviewed every phase report and decided what could merge. Implementation, tests and measurements were produced with Claude (Anthropic) as a coding agent working under those instructions and constraints. The rule throughout was that nothing counts as done unless a recorded test shows it.

## Five-minute walkthrough

1. **The problem is admission, not scheduling.** A namespace `ResourceQuota` refuses pods when they are created. A Blue/Green release briefly needs two copies. When Flagger scales up Green into a tight quota, Green takes the room production's HPA needs. In the experiment, production stayed at 3 of 5 replicas for 120 s while quota refused 16 production pods. More nodes cannot help (they act after admission), and PriorityClass preemption cannot help (it reorders pods quota already admitted).
2. **Gate the release, not the pods.** CapacityOps answers Flagger's `confirm-rollout` webhook before Green exists (D1). A mutating or validating webhook on pods was rejected: it would put the operator in production's data path, and a pod-level refusal is exactly the partial-Green failure we want to avoid.
3. **Predict like the API server does.** The engine charges each pod exactly as quota admission would: init containers versus sidecars, RuntimeClass overhead, LimitRange defaults, every resource, every overlapping quota separately. An envtest suite compares the engine with the real kube-apiserver admission chain on 32 cases. Anything it cannot model returns `Unknown` or `Unsupported`, never `Fits`.
4. **Protect production explicitly.** The decision reserves the release's peak demand across Green, promotion, rollback and cleanup, *plus* production's next HPA scale-up step computed from the HPA's real `behavior` (`NextScaleUp`). Other policies (`Percentage`, `FixedReplicas`, `MaxReplicas`) trade more queued releases for more protection.
5. **Make approvals atomic without a lock service.** Reservations live in a ledger in `CapacityPolicy.status`, changed only by compare-and-swap on `resourceVersion`. A 409 means re-read everything, recompute and retry; never re-send an old decision. Two operator replicas deciding at once cannot both win the same capacity (tested with two managers and no leader election).
6. **Be honest about what a logical reservation is.** It coordinates CapacityOps-managed releases; Kubernetes knows nothing about it. Unmanaged workloads can still take the capacity, and CapacityOps can detect that but not prevent it.

## Problem discovery

The design started from measurement, not assumption. Phase 1 ran Flagger 1.45.0 without CapacityOps on Kind and recorded what actually happens ([experiments](experiments/phase1/README.md)):
- a partially fitting Green stalls until the progress deadline, holding the quota it got;
- a Green that leaves one pod free while production's HPA wants two more produces a deadlock: production stuck at 3 of 4, rollout frozen;
- a refusing `confirm-rollout` webhook holds Green at zero indefinitely, with no rollback, which made it the right lever.

Several assumptions written before Phase 1 turned out to be wrong, and the measurements replaced them:
- Flagger's webhook checksum is not the release identity, so CapacityOps hashes the live pod template itself (D8, D20).
- Green starts at a replica count Flagger derives from the target and its HPA (measured in Phase 1), not at the HPA maximum, so reserving Green at `maxReplicas` was dropped in favour of its actual starting size (D9 revised by D14).
- Re-applying a manifest with `spec.replicas` creates Green pods without asking the gate (KI-10).

## Kubernetes quota semantics that mattered

- Admission charges pods synchronously; the quota controller releases usage asynchronously after deletion. Terminating pods stay charged. The engine never counts a terminating pod as released, and any doubt counts twice, never zero times (R3).
- A quota with a CPU or memory resource refuses containers that do not set it. The engine reports that as `AdmissionWouldReject` instead of predicting a fit.
- Scoped quotas (`Terminating`, `BestEffort`, `PriorityClass`, `CrossNamespacePodAffinity`) apply only to matching pods. The engine evaluates each one against the release's pods; an unknown scope is `Unsupported`, never ignored (D16).
- `status.hard` lags `spec.hard` until the quota controller syncs it; until then the decision is `Unknown` (R10).

## Distributed concurrency

The first design (D2, D3) made decisions only in the leader under a per-namespace mutex, with the reservation stored on each `ReleaseRequest`. The architecture review rejected it: leader election does not prevent two processes from acting during a lease handover, and reservations spread over many objects cannot be updated atomically. The replacement (D12):
- one ledger object per policy, so one compare-and-swap covers every reservation that competes for the same quota;
- decisions read through an uncached API reader; the informer cache only triggers reconciles;
- on conflict: re-read the ledger *and* the capacity inputs, recompute, retry with bounded backoff;
- `ReleaseRequest.status` is a report only. Authorization means "the ledger holds a valid entry for this request's UID and identity" (architecture §6.5). A forged or stale status authorizes nothing.

Measured cost (envtest, [benchmarks](benchmarks.md) §2): an approval is 17 API calls and 2 writes at any ledger size. Eight requests racing through two reconcilers produced 28 conflicts and still exactly one reservation each. The trade-off is object size: 256 entries make a 622 KB object rewritten on every change (R13). Per-namespace sharding is the documented fallback.

A compare-and-swap on one object is not a transaction across several. That is why a namespace may belong to exactly one policy (D15, D21), and why OpenShift-style quotas shared across namespaces are out of scope until cross-object coordination is designed.

## Reservation ownership and crash recovery

A ledger entry moves through `Reserved` (approved, unclaimed) → `Active` (Flagger started Green) → `Releasing`, and it is removed only when the release's pods are gone (`ReleaseSafe`). Rules that came out of failure analysis:
- only unclaimed entries expire or are revoked; an active release never loses its reservation because a timer fired (D22);
- the ledger is written before the request status, so a crash between the two leaves a reservation the next reconcile finds and reports. Recovery is idempotent; legal phase transitions allow the skip;
- no finalizer on requests (D23): a sweeper removes entries whose request is gone, in one compare-and-swap per pass (D28);
- C05–C12 and T25 test crashes between steps, restarts, deletion and same-name recreation, and two managers at once.

## GitOps and Flagger integration

GitOps controllers and Flagger own the workloads; CapacityOps owns nothing but its own CRDs. It never writes Deployments, pods, HPAs or quotas, so it cannot fight their reconcile loops. Facts from the Flagger 1.45.0 source and Kind runs shaped the integration:
- every promotion creates a new primary ReplicaSet, which lets CapacityOps attribute promoted pods by creation time and stop counting them twice (D32);
- every Canary status write sets `lastTransitionTime`, so only a terminal phase newer than the reservation counts (D31);
- Flagger calls `confirm-rollout` only when a rollout starts. **A revision pushed mid-rollout is not gated again** (KI-3). The Phase D design (D11, D36) aborts such a revision through the `rollback` hook, but Kind showed that Flagger calls that hook only after Green is ready, and a revision that does not fit never gets there. This was the most important negative result of Phase D. The fix is an admission-level revision lock (*unreleased*, D37).

## Admission control trade-offs

Admission enforcement was kept out of v1.0.0-alpha.1 on purpose. The architecture separates four layers (D18): calculation, logical reservation, admission validation and actual enforcement. A `ValidatingAdmissionPolicy` can refuse a template change cheaply and without a webhook in the data path, but it cannot perform a transactional reservation, and two independent admission decisions are not atomic. Production scaling, pods and status must never be matched by such a policy, or CapacityOps would become a production availability risk. The unreleased development work follows these rules.

## Stateful storage safety

The storage preflight is pure and read-only (D34). It resolves each claim to the backing volume (CSI driver and volume handle, hashed before storage) and never compares claim names (D35). Two claims bound to the same volume are the same storage. It refuses shared writable access on RWO, RWOP and RWX, and returns `Unknown` when identity cannot be established. On Kind, the local-path driver let two pods mount one RWO volume on the same node. That is a reminder that this is an API-level check, not a driver-level guarantee (KI-5), and that application data compatibility is a separate problem altogether (KI-19).

## CI/CD and test methodology

- **envtest** for anything the API server decides: CRD validation, quota admission parity, compare-and-swap concurrency, RBAC (the operator's generated role is used to prove what it *cannot* do). It never attaches to an existing cluster: `USE_EXISTING_CLUSTER` is forced off and tests run with `KUBECONFIG=/dev/null`.
- **Kind in GitHub Actions** for anything only real controllers and Flagger can show. Scripts refuse to run outside GitHub-hosted runners, one job at a time, 30 minutes each, pinned images and checksums, read-only tokens.
- **Measurement before claims.** The HPA experiment's first run failed its own baseline checks (production was never starved), so it was recalibrated before anything was claimed. Results state the commit and run ID.
- **Safety of the developer's machine.** The lab uses its own kubeconfig and a guard (57 tests) that refuses any cluster that is not the dedicated one.

## Security and least privilege

Read-only access to everything it evaluates; writes only to its own CRDs, request creation (for the gate) and Events; no cluster-admin. This is verified by envtest test C25 using the generated role. The container is a non-root distroless image with a read-only root filesystem and no capabilities. Known gaps in this release: no gate authentication or NetworkPolicy (KI-4). See [threat-model.md](threat-model.md).

## Known architectural limitations

Logical-only reservations (KI-1, KI-2), the mid-rollout revision gap (KI-3), quota-only capacity with no node awareness (KI-6), one HPA step of protection by default (KI-7), and namespace-local quota domains. The full register is [KNOWN_ISSUES.md](../KNOWN_ISSUES.md).

## Future compatibility

The engine works on platform-neutral *constraint domains* (D15), not on namespaces, so a future `ClusterResourceQuota` adapter can describe a quota that charges several namespaces without changing the fit test. The hard part is reservations across those namespaces, which needs a coordination design (architecture §11.2). The Dockerfile takes its build image as a build argument for mirrored or disconnected registries, and the image runs as a non-root UID; operation under OpenShift's arbitrary UIDs has not been tested.

## Lessons learned

- Measure the platform you integrate with before designing against it; several Phase 0 assumptions about Flagger were wrong.
- Leader election is not concurrency control. Use the API server's optimistic concurrency where the data lives.
- A status field that looks like an approval will be trusted by someone; make the authoritative record separate and say so.
- Negative results belong in the documentation. The mid-rollout gap (KI-3) is documented with its evidence, not hidden behind a mitigation.
- An experiment has to prove its baseline is valid before its comparison means anything.
