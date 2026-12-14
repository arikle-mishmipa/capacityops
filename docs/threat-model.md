# Threat model: v1.0.0-alpha.1

This describes what CapacityOps v1.0.0-alpha.1 protects, which components are trusted, and which protections are **not** in this release. Protections that exist only on the unmerged development branch are marked *unreleased*.

## What CapacityOps protects

Within a namespace governed by an enforce-mode `CapacityPolicy`, CapacityOps protects quota capacity that production needs for its next HPA scale-up from being consumed by a **Flagger-managed Blue/Green release that goes through the gate**. It also coordinates such releases so that two of them are never approved against the same capacity.

It does not protect against:
- workloads that do not go through the gate: other Deployments, pods, `kubectl scale`, a manifest that sets `spec.replicas` (KI-2, KI-10);
- a revision pushed while a rollout is in progress (KI-3);
- physical node shortage (KI-6);
- application-level data problems (KI-19).

## Assets

| Asset | Where | Why it matters |
|---|---|---|
| Reservation ledger | `CapacityPolicy.status` | the only source of authorization for a release (D12) |
| Release decisions | `ReleaseRequest.status` | a report; never authorizes on its own |
| Policy configuration | `CapacityPolicy.spec` (cluster-scoped) | sets mode and protection for many namespaces |
| Production availability | governed namespaces | the purpose of the operator; it must not depend on CapacityOps being up |

## Trust boundaries

| Component | Trusted for | Notes |
|---|---|---|
| Kubernetes API server and etcd | the truth about quota, workloads and the ledger | decisions read through an uncached reader; the ledger is written only by `resourceVersion` compare-and-swap |
| Flagger (1.45.0) | calling the gate at the documented points and honouring its answers | Flagger's behaviour was measured (Phase 1) and read from its source |
| Cluster administrators and policy editors | policy content | a policy editor can remove the ledger finalizer and so drop logical reservations; treat that role as administrative |
| In-cluster callers of the gate | **not** trusted | see "Gate" below |
| Users who can create `ReleaseRequest`s | submitting requests in their own namespace only | they cannot write status or the ledger |

## Controls in this release

- **Least-privilege RBAC.** Read-only access to pods, Deployments, ReplicaSets, HPAs, quotas, LimitRanges, namespaces, RuntimeClasses, PVCs, PVs, StorageClasses and Flagger Canaries. Write access only to its own CRDs (request status, policy status and finalizer), `create` on `ReleaseRequest`s (the gate creates them) and Events. No create, delete, update, patch or scale on workloads, pods, quotas or storage. No cluster-admin. Verified against a real API server using that role only (envtest C25).
- **Authorization comes only from the ledger.** A forged or stale `ReleaseRequest` status authorizes nothing; the gate answers 200 only when the ledger holds a valid entry for the target's live revision.
- **The live state decides.** A gate caller cannot choose the revision (identity is computed from the target's live pod template) or force an approval the ledger would not hold.
- **Fail closed.** Inputs the engine cannot model produce `Unknown` or `Unsupported`, never `Fits`. In enforce mode an unavailable operator means Flagger waits at `confirm-rollout`.
- **Production independence.** Running workloads, the primary Deployment and HPA scaling never depend on CapacityOps. The `rollback` hook fails open (KI-14) so that an unavailable operator never aborts a rollout.
- **Container hardening.** Distroless non-root image, `runAsNonRoot`, read-only root filesystem, all capabilities dropped, seccomp `RuntimeDefault`, resource requests and limits, liveness and readiness probes.
- **Gate exposure.** Plain HTTP on a separate port behind a ClusterIP Service; never exposed outside the cluster by the shipped manifests.

## Known gaps in this release

| Gap | Effect | Status |
|---|---|---|
| No caller authentication on the gate; no NetworkPolicy (R23) | any in-cluster workload that can reach the Service can send gate requests; it can trigger evaluations and ledger activity but cannot choose a revision or force an approval | KI-4; unreleased fix (D39) |
| No admission-level revision lock (R5, R30) | a mid-rollout revision is not re-gated by Flagger | KI-3; unreleased fix (D37) |
| Logical reservations | unmanaged workloads consume reserved capacity | KI-1, KI-2 |
| No TLS between Flagger and the gate | traffic is in-cluster plain HTTP | roadmap |
| No break-glass mechanism other than removing the webhooks from the Canary | recovery requires editing the Canary | unreleased (D40) |
| Single replica | the gate is unavailable while the operator restarts; Flagger waits | KI-8 |

## Recommendations for evaluators

- Run CapacityOps only on disposable or non-production clusters.
- Where your CNI enforces NetworkPolicy, allow ingress to the gate port only from the Flagger namespace.
- Grant `CapacityPolicy` write access only to platform administrators.
- Keep unmanaged workloads out of governed namespaces.
