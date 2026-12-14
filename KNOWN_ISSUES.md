# Known issues: v1.0.0-alpha.1

This register covers **v1.0.0-alpha.1**, the first public technical preview. Every entry applies to this release unless it says otherwise. Risk IDs (`R…`) and decision IDs (`D…`) are the project's existing identifiers from [docs/architecture.md](docs/architecture.md) §9–§10; they are kept so evidence can be traced.

"Unreleased fix" means an implementation exists on an unmerged development branch. It is **not** part of this release and has not been approved.

**Categories.** *Confirmed defect*: behaviour that is wrong and was reproduced. *Architectural limitation*: a boundary of the current design, by intent or not yet addressed. *Unsupported*: a capability that does not exist in this release. *Unverified risk*: a plausible problem that has not been reproduced against this release.

Severity reflects impact inside a namespace governed by an enforce-mode policy: **High** can let a release consume capacity production needs, or block releases; **Medium** narrows a guarantee; **Low** is operational.

## Summary

| ID | Title | Category | Severity | Status |
|---|---|---|---|---|
| [KI-1](#ki-1-reservations-are-logical) | Reservations are logical and hold no Kubernetes quota | Architectural limitation | High | open, by design |
| [KI-2](#ki-2-unmanaged-workloads-can-consume-reserved-capacity) | Unmanaged workloads can consume reserved capacity | Architectural limitation | High | open |
| [KI-3](#ki-3-a-mid-rollout-revision-that-does-not-fit-can-partly-start) | A mid-rollout revision that does not fit can partly start (R5, R30) | Confirmed defect | High | open; unreleased fix |
| [KI-4](#ki-4-the-gate-has-no-caller-authentication-or-networkpolicy) | The gate has no caller authentication or NetworkPolicy (R23) | Architectural limitation | High | open; unreleased fix |
| [KI-5](#ki-5-storage-checks-are-api-level-only) | Storage checks are API-level only (R28, R27) | Architectural limitation | Medium | open |
| [KI-6](#ki-6-physical-node-capacity-is-not-evaluated) | Physical node capacity is not evaluated | Architectural limitation | Medium | open |
| [KI-7](#ki-7-nextscaleup-protects-one-scale-up-step) | `NextScaleUp` protects one scale-up step (R14) | Architectural limitation | Medium | open, by design |
| [KI-8](#ki-8-single-replica-high-availability-not-verified) | Single replica; high availability not verified (R19) | Unsupported | Medium | open; unreleased work |
| [KI-9](#ki-9-installation-from-source-only) | Installation from source only: no Helm chart, no published image | Unsupported | Medium | open; unreleased work |
| [KI-10](#ki-10-a-manifest-specreplicas-bypasses-the-gate) | A manifest `spec.replicas` bypasses the gate (R6) | Architectural limitation | Medium | documented requirement |
| [KI-11](#ki-11-inputs-the-engine-cannot-see) | Inputs the engine cannot see: mutating webhooks, pod-level resources, DRA (R11, R15) | Architectural limitation | Medium | open |
| [KI-12](#ki-12-green-hpa-growth-is-not-reserved) | Green HPA growth during analysis is not reserved (R16) | Architectural limitation | Low | reported per release |
| [KI-13](#ki-13-direct-releaserequests-are-advisory) | Direct `ReleaseRequest`s are advisory (R17) | Architectural limitation | Medium | open |
| [KI-14](#ki-14-the-rollback-hook-fails-open) | The `rollback` hook fails open when CapacityOps is down (R24) | Architectural limitation | Low | by design |
| [KI-15](#ki-15-operational-limits-of-the-ledger-and-queue) | Ledger, queue and policy operational limits (R13, R20, R21, R22) | Architectural limitation | Low | open |
| [KI-16](#ki-16-flagger-coupling) | Flagger coupling: version drift, promoted-pod attribution (R25, R29) | Unverified risk | Medium | pinned to Flagger 1.45.0 |
| [KI-17](#ki-17-defects-found-on-the-development-branch) | Two defects found on the development branch may also apply here | Unverified risk | Medium | under review |
| [KI-18](#ki-18-unsupported-platforms-and-workloads) | Unsupported: StatefulSet rollouts, OpenShift shared quota, other strategies | Unsupported | — | roadmap |
| [KI-19](#ki-19-application-level-data-compatibility) | Application-level data compatibility is out of scope | Out of scope | — | by design |
| [KI-20](#ki-20-audit-mode-flagger-requests-stay-approved) | Audit-mode Flagger requests stay `Approved` after the rollout ends | Confirmed defect | Low | open; unreleased fix |
| [KI-21](#ki-21-a-request-refused-mid-rollout-stays-queued) | A request refused mid-rollout stays `Queued` until `queueTimeout` | Confirmed defect | Low | open |

---

### KI-1 Reservations are logical
- **Category / severity:** architectural limitation / High. **Affected:** v1.0.0-alpha.1, every configuration.
- **Description:** a reservation is an entry in `CapacityPolicy.status`. It coordinates CapacityOps-managed releases with each other; Kubernetes quota admission does not know about it. An approval means "these pods would be admitted by quota at the time of the decision", not "this capacity is held".
- **Impact:** between approval and the creation of Green pods, anything else can use the capacity, and Green pods can then be refused by quota.
- **Mitigation:** CapacityOps re-checks unclaimed approvals on every reconcile and at every gate call, and revokes them when they no longer fit (R1); it reports `CapacityConflict` for active ones. Keep unmanaged workloads out of governed namespaces.
- **Proposed resolution:** admission-level guardrails for governed namespaces (roadmap); placeholder pods were evaluated and deliberately not implemented (architecture §11.3).
- **Status:** open, by design for this release.

### KI-2 Unmanaged workloads can consume reserved capacity
- **Category / severity:** architectural limitation / High. **Affected:** namespaces where workloads are created outside the Flagger gate.
- **Description:** pods, Deployments and scaling that do not go through a CapacityOps-managed release are not gated. They consume quota normally, including quota a managed release was approved for. This was reproduced in envtest (Phase C test C14).
- **Impact:** a managed release can be approved and then find its quota gone. CapacityOps detects and reports the conflict; it cannot prevent it.
- **Mitigation:** treat CapacityOps as coordination between managed releases, not as quota enforcement.
- **Proposed resolution:** namespace guard mode with admission policies (roadmap; not in this release).
- **Status:** open.

### KI-3 A mid-rollout revision that does not fit can partly start
- **Category / severity:** confirmed defect / High. **IDs:** R5, R30, D36. **Affected:** Flagger-managed targets in enforce mode.
- **Description:** Flagger asks the gate (`confirm-rollout`) only when a rollout starts. A new revision pushed while a rollout is in progress is applied to Green by Flagger without asking again. If that revision does not fit, the Deployment creates the pods that fit, quota refuses the rest, and the admitted pods hold quota until the Deployment's progress deadline expires. CapacityOps can abort a refused mid-rollout revision only through Flagger's `rollback` hook, which Flagger calls only after Green is ready. Reproduced on Kind (Phase D scenario K06a).
- **Impact:** partial Green consumes quota and can starve production HPA scale-up until the progress deadline (600 s by default).
- **Mitigation:** set a short `spec.progressDeadlineSeconds` (60–120 s) on managed target Deployments, and avoid pushing new revisions while a release is in progress. These bound the impact; they do not prevent it.
- **Proposed resolution:** lock the approved revision at admission while its reservation is held. **Unreleased fix** on the development branch (decision D37), verified there on Kind; not part of this release.
- **Status:** open.

### KI-4 The gate has no caller authentication or NetworkPolicy
- **Category / severity:** architectural limitation / High. **IDs:** R23. **Affected:** every installation.
- **Description:** the gate is served over plain HTTP by a ClusterIP Service, reachable from inside the cluster only. It does not authenticate callers, and no NetworkPolicy restricts which pods can reach it.
- **Impact:** a workload inside the cluster that can reach the Service can send gate requests. Callers cannot choose the revision or force an approval (every answer is computed from live cluster state and the ledger), but they can trigger evaluations and ledger activity.
- **Mitigation:** do not expose the gate outside the cluster; restrict access with your own NetworkPolicy if your CNI enforces it; run the evaluation only on clusters whose workloads you trust.
- **Proposed resolution:** NetworkPolicy and caller verification against live Flagger pods. **Unreleased fix** on the development branch (D39); not part of this release.
- **Status:** open.

### KI-5 Storage checks are API-level only
- **Category / severity:** architectural limitation / Medium. **IDs:** R27, R28. **Affected:** releases whose pods mount PersistentVolumeClaims.
- **Description:** the storage preflight compares volume identities and access modes from the Kubernetes API. It does not verify CSI driver behaviour, attach and detach, or node topology; on Kind, the local-path driver let two pods mount one RWO volume on the same node, which the API-level check cannot see. A Blue/Green release whose pods share any writable claim with production always conflicts at promotion in enforce mode (R27). Storage whose identity cannot be established is `Unknown`, never safe.
- **Impact:** a release that the API allows may still fail at the driver level; such workloads cannot be released Blue/Green through CapacityOps in enforce mode.
- **Mitigation:** use separate volumes per release, or another release method for stateful workloads.
- **Status:** open; driver-level checks are future work.

### KI-6 Physical node capacity is not evaluated
- **Category / severity:** architectural limitation / Medium. **Affected:** every installation.
- **Description:** CapacityOps models namespace quota, not nodes. An approval does not mean the pods will be scheduled: node capacity, affinity, taints, topology spread and Cluster Autoscaler limits are not evaluated.
- **Impact:** an approved release can still have pods pending for node capacity.
- **Status:** open; listed as future work (architecture §11.5).

### KI-7 `NextScaleUp` protects one scale-up step
- **Category / severity:** architectural limitation / Medium. **IDs:** R14, D14. **Affected:** policies using the default `hpaProtection.mode: NextScaleUp`.
- **Description:** the default protects production's next HPA scale-up step, computed from the HPA's `behavior`. It does not guarantee that production can grow to `maxReplicas` during a long rollout.
- **Mitigation:** use `Percentage`, `FixedReplicas` or `MaxReplicas` for stronger protection, at the cost of more queued releases.
- **Status:** open, by design.

### KI-8 Single replica; high availability not verified
- **Category / severity:** unsupported / Medium. **IDs:** R19. **Affected:** every installation.
- **Description:** the manifests run one replica. Leader election and the compare-and-swap ledger were tested with two managers in envtest, but a highly available deployment was not verified on a real cluster in this release. While the operator is down, Flagger waits at `confirm-rollout` (enforce mode); running production workloads are unaffected.
- **Status:** open; HA work exists on the development branch, unreleased.

### KI-9 Installation from source only
- **Category / severity:** unsupported / Medium. **Affected:** every installation.
- **Description:** this release has no Helm chart and no published container image. Install by building the image from source and applying the Kustomize manifests ([docs/quickstart.md](docs/quickstart.md)).
- **Status:** open; a Helm chart and multi-arch image build exist on the development branch, unreleased.

### KI-10 A manifest `spec.replicas` bypasses the gate
- **Category / severity:** architectural limitation / Medium. **IDs:** R6. **Affected:** Flagger targets whose manifest sets `spec.replicas`.
- **Description:** re-applying a target manifest that sets `spec.replicas` scales Green directly, without Flagger asking the gate (measured in Phase 1, E8d).
- **Mitigation:** omit `spec.replicas` from managed target manifests (documented requirement).
- **Status:** documented; detection beyond `CapacityConflict` reporting is future work.

### KI-11 Inputs the engine cannot see
- **Category / severity:** architectural limitation / Medium. **IDs:** R11, R15, R12. **Affected:** clusters with mutating admission webhooks that change pod resources; pods using pod-level resources or DRA claims.
- **Description:** the engine predicts each pod's charge from its template, LimitRange and RuntimeClass. Mutating webhooks that change resources are invisible to it (stated as an assumption in every decision). Pod-level resources and DRA claims make the decision `Unsupported`, which blocks such workloads in enforce mode.
- **Status:** open.

### KI-12 Green HPA growth is not reserved
- **Category / severity:** architectural limitation / Low. **IDs:** R16. **Affected:** Canaries whose Green has its own HPA.
- **Description:** growth of Green's own HPA during analysis is not reserved. It is reported on the request (`CandidateHPAGrowthNotReserved`), and growth beyond the plan raises `CapacityConflict`.
- **Status:** reported per release.

### KI-13 Direct `ReleaseRequest`s are advisory
- **Category / severity:** architectural limitation / Medium. **IDs:** R17. **Affected:** releases submitted as `ReleaseRequest` objects without Flagger.
- **Description:** without the Flagger gate nothing stops a Deployment from rolling out before approval, after expiry or after cancellation. A direct request is a capacity check and a reservation, not an enforcement point.
- **Status:** open.

### KI-14 The `rollback` hook fails open
- **Category / severity:** architectural limitation / Low. **IDs:** R24, D33.
- **Description:** if CapacityOps is down during an analysis, the `rollback` hook does not abort a mid-rollout revision. This is deliberate: an unavailable operator must not abort rollouts.
- **Status:** by design.

### KI-15 Operational limits of the ledger and queue
- **Category / severity:** architectural limitation / Low. **IDs:** R13, R20, R21, R22.
- **Description:**
  - one `CapacityPolicy` holds at most 256 reservation entries; every write rewrites the object (a full ledger measured 577,549 bytes, 37% of etcd's default limit);
  - overlapping policy selectors are not refused at creation; affected namespaces report `NamespaceConflict` and block in enforce mode until fixed;
  - removing the operator before its policies leaves the ledger finalizer in place (remove policies first; manual recovery in architecture §6.9);
  - a large release at the head of a namespace queue blocks that queue for up to `queueTimeout`.
- **Status:** open.

### KI-16 Flagger coupling
- **Category / severity:** unverified risk / Medium. **IDs:** R25, R29.
- **Description:** the Canary is read unstructured from `flagger.app/v1beta1`, and promoted pods are attributed from ReplicaSet creation times on the assumption that Flagger creates a new primary ReplicaSet per promotion. Both were verified for Flagger 1.45.0 only.
- **Mitigation:** pin Flagger 1.45.0; re-run the Kind scenarios before using another version.
- **Status:** pinned.

### KI-17 Defects found on the development branch
- **Category / severity:** unverified risk / Medium.
- **Description:** two defects were found and fixed on the unreleased development branch. Both involve a gate request arriving for a revision Flagger has already finished with (a repeated `confirm-rollout` for a revision just promoted; a request opened for a revision Flagger then abandoned before starting it). On the development branch each could leave an unneeded reservation in place until it expired, delaying other releases in the namespace. They were found with code this release does not contain; whether this release shows the same behaviour has **not** been tested.
- **Mitigation:** an unneeded reservation expires after the policy's `approvalTTL`, or can be released by deleting its `ReleaseRequest`.
- **Status:** under review; to be tested against this release before v1.0.0-alpha.2.

### KI-18 Unsupported platforms and workloads
- Native StatefulSet rollout management.
- OpenShift `ClusterResourceQuota` and quotas shared across namespaces (a compare-and-swap on one policy is not a transaction across several; see architecture §11.2). OpenShift itself has not been tested.
- Flagger Canary (traffic-shifting) analysis, service meshes, Argo Rollouts, plain Deployment rollouts without a gate.
- Flagger versions other than 1.45.0; Kubernetes versions other than those tested ([docs/compatibility.md](docs/compatibility.md)).

### KI-19 Application-level data compatibility
CapacityOps does not understand database schemas, application locking, file formats, replication or quorum, migrations, or data compatibility during rollback. Separate volumes do not guarantee that two application versions can share data safely.

### KI-20 Audit-mode Flagger requests stay `Approved`
- **Category / severity:** confirmed defect / Low. **Affected:** namespaces governed by an audit-mode policy with the Flagger gate configured.
- **Description:** in audit mode, a `ReleaseRequest` created for a Flagger release is not moved to a terminal phase when the rollout ends; it stays `Approved`. Audit mode holds no enforceable reservation, so releases are not blocked, but `kubectl get releaserequests` shows stale state.
- **Mitigation:** delete finished audit-mode requests; audit mode does not need the gate webhooks at all.
- **Proposed resolution:** follow the Canary to its end state in audit mode too. **Unreleased fix** on the development branch (D38).
- **Status:** open.

### KI-21 A request refused mid-rollout stays `Queued`
- **Category / severity:** confirmed defect / Low. **Affected:** enforce mode, revisions refused through the `rollback` hook (KI-3).
- **Description:** after Flagger aborts a mid-rollout revision that CapacityOps refused, that revision's request stays `Queued` until the policy's `queueTimeout`, although Flagger will not roll it out again unless the target changes.
- **Mitigation:** delete the request, or keep `queueTimeout` short.
- **Status:** open.

## Reporting a new issue

Use the [issue templates](.github/ISSUE_TEMPLATE). Report security problems privately as described in [SECURITY.md](SECURITY.md), not in a public issue.
