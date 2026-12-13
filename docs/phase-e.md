# Phase E: admission guardrails, gate security, break-glass, HA and packaging

Date: 2026-12-13. Branch: `feature/phase-e`. This document is the Phase E design record: what each guardrail guarantees, how it fails, how to operate it, and the evidence for it. Test results are in §11 and in [PROJECT_STATUS.md](../PROJECT_STATUS.md). Architecture decisions D37–D43 and risks R31–R38 are recorded in [architecture §9 and §10](architecture.md).

**Scope.** CapacityOps protects releases inside its supported model: Deployments released by Flagger (Blue/Green, `provider: kubernetes`) or by direct ReleaseRequests, in namespaces selected by a CapacityPolicy. It does not protect arbitrary workloads, pods created outside that model, or StatefulSets.

## 1. Five things that are easy to confuse

| Layer | What it is | Guarantee | Where it runs |
|---|---|---|---|
| **Static admission validation** | CEL rules on one object at a time (`ValidatingAdmissionPolicy`) | an object that breaks the rule is refused by the API server, whether or not CapacityOps runs | kube-apiserver |
| **Revision locking** | a static rule whose parameter is the ledger: while a Deployment has an open ledger entry its pod template cannot change | a reserved release keeps the revision that was approved; holds while CapacityOps is down | kube-apiserver (reads `CapacityPolicy.status` through the policy's parameter informer) |
| **Logical reservation** | a ledger entry written with compare-and-swap (§6 of the architecture) | managed releases are never approved against the same capacity | CapacityOps |
| **Dynamic capacity validation** | the engine's fit test against live quota, LimitRanges, HPAs and the ledger | an answer for one snapshot; re-checked at each gate call and reconcile | CapacityOps |
| **Actual quota enforcement** | Kubernetes `ResourceQuota` admission | the only layer that stops a pod from consuming quota; it knows nothing about reservations | kube-apiserver |

A reservation holds no Kubernetes quota. Admission validation does not make it hold any: it only stops the reserved workload from changing under the reservation. An unmanaged pod can still consume quota a managed release has reserved (R17, CAP-23); the release then queues or fails at quota admission, and CapacityOps reports `CapacityConflict`.

## 2. Admission architecture (D37)

**Evaluated first: `ValidatingAdmissionPolicy`** (GA in Kubernetes 1.30). Its guarantees are sufficient for every Phase E requirement, so no admission webhook was added.

| Requirement | VAP? | How |
|---|---|---|
| refuse a template change while a release is reserved | yes | `paramKind: CapacityPolicy`, `paramRef.selector: {}`; CEL reads `params.status.reservations` (measured in envtest: denial 2.6 ms after the ledger write, no retry) |
| confirm the lock is in force before approving | yes | the same policy refuses a dry-run probe with a fixed message (§3) |
| protect ledger and approval status | yes | `request.userInfo.username` must be the operator's ServiceAccount |
| authorize break-glass | yes | `authorizer` check on a virtual resource (§6) |
| require the gate on enforced Canaries | yes | `namespaceObject` labels evaluated against each policy's selector |
| refuse a pod that would eat reserved capacity | **no** | needs quota usage and arithmetic over the ledger at pod admission: a webhook on the pod path. Not built (D41): its failure mode would sit in production recovery's path |

**Limits of CEL policies** (each is reflected in a fail-closed rule or a documented risk):
- **No transactions.** Two admission requests are evaluated independently; two concurrent template updates can both pass before the lock exists. The gate closes this: it re-reads the target after confirming the lock and answers 200 only if the live revision is the approved one (E09). The two decisions are not atomic; the re-read makes the outcome safe.
- **Parameters come from an informer in each API server.** A new ledger entry becomes visible to the policy after a short delay, independently in every API server (R31). The confirmation probe (§3) proves visibility only on the API server that answered it.
- **No arithmetic over live usage.** CEL cannot read `ResourceQuota.status.used` or list pods.
- **Missing parameters.** `parameterNotFoundAction: Allow`: with no CapacityPolicy there is nothing to lock. A policy with no status has no entries, so nothing is locked; the gate then refuses to approve because the probe is not refused (§3).
- **Absent fields are errors in CEL.** `request.subResource` and `request.dryRun` are absent when empty or false; every optional field is guarded with `has()`. With `failurePolicy: Fail` an unguarded field would deny every matching request (a real defect found by envtest during Phase E).
- **Cost.** Each lock check is one `exists` over at most 256 ledger entries per policy, well inside the per-expression cost budget.

**Policies shipped in the chart** (each can be switched off in `values.yaml`):

| Policy | Matches | Refuses | Never evaluated |
|---|---|---|---|
| `revision-lock` | Deployment CREATE, UPDATE (template changed), DELETE; operator dry-run probes | a change to a Deployment that is the target of a `Reserved` or `Active` entry in any ledger, unless an Active break-glass grant covers it | scale subresource, `spec.replicas`-only updates, status, metadata-only updates, `kube-system`, `kube-public`, `kube-node-lease` (configurable), pods, ReplicaSets, HPAs |
| `status-integrity` | `capacitypolicies/status`, `releaserequests/status` UPDATE; ReleaseRequest CREATE with `spec.source: Flagger` | any writer but the operator ServiceAccount | direct ReleaseRequests (`source: Direct`), spec edits |
| `breakglass` | CapacityPolicy CREATE, UPDATE | an added or changed grant whose `requestedBy` is not the caller, or whose caller may not `create` `breakglasses` in the grant's namespace | removing a grant |
| `require-gate` | Flagger Canary CREATE, UPDATE | a Canary in a namespace selected by an **enforce-mode** policy that does not call the CapacityOps gate at both `confirm-rollout` and `confirm-promotion`, unless an Active break-glass grant covers it | audit namespaces, unselected namespaces, Canary status |

**Fail-open and fail-closed, by operation.**

| Operation | CapacityOps down | Policy cannot be evaluated (`failurePolicy: Fail`) | Chart uninstalled |
|---|---|---|---|
| New managed release (template change of an unlocked target) | admitted; Flagger's gate call fails, so the rollout waits (**closed**) | not matched (template changes of unlocked targets are allowed by the rule itself only after evaluation: **closed**, the change is refused) | admitted; no gate, no lock (**open**, nothing left behind) |
| Template change of a locked target | refused (**closed**) | refused (**closed**) | admitted |
| Production scaling (HPA, `kubectl scale`, scale subresource) | admitted | **never matched**: admitted | admitted |
| Production recovery (pod replacement, primary rollback, node drain) | admitted: pods, ReplicaSets and the primary are not guarded | admitted (not matched) | admitted |
| Break-glass grant | admitted if authorized; honoured by the lock at once; status written when CapacityOps returns | refused (**closed**: a grant needs a successful authorization check) | n/a |
| Audit-mode namespaces | nothing is locked (audit writes no ledger entries) | nothing matched except Deployment changes, which are allowed (no entries) | n/a |

"Cannot be evaluated" means a CEL runtime error or the API server's parameter informer not being synced. Matching is narrowed by `matchConditions` first, so scaling and status writes never reach evaluation and cannot fail closed.

## 3. Revision lock (D37) and its state machine

The lock is the ledger: an entry in state `Reserved` or `Active` locks its target Deployment's pod template (and its deletion). `Releasing` and removed entries do not lock. Break-glass grants unlock one namespace or one workload.

```mermaid
stateDiagram-v2
    [*] --> Unlocked
    Unlocked --> Pending: ledger CAS writes a Reserved entry (approval)
    Pending --> Confirmed: dry-run probe refused with "capacityops-lock-confirmed"
    Pending --> Unlocked: probe never refused (20 tries) -> gate answers 503, entry expires unclaimed
    Confirmed --> Answered200: re-read target == approved revision
    Confirmed --> Superseded: re-read target != approved revision -> 409, request superseded
    Answered200 --> Active: Green pods attributed (rollout started)
    Active --> Releasing: Canary Succeeded / Failed, request cancelled or superseded
    Releasing --> Unlocked: ReleaseSafe (Green gone or promoted), entry removed
    Confirmed --> Covered: Active break-glass grant
    Active --> Covered: Active break-glass grant
    Covered --> Active: grant removed, Expired or Invalid
    Superseded --> Unlocked: entry released
```

**Before the approval is usable.** The gate answers `confirm-rollout` with 200 in enforce mode only after:
1. the ledger entry exists (CAS write);
2. a dry-run create of a ReleaseRequest annotated `capacityops.io/lock-probe: <target>` is refused by the `revision-lock` policy with the message `capacityops-lock-confirmed`, which proves that this API server's policy sees the entry; and
3. the target is re-read and its revision equals the approved identity.

Otherwise it answers 503 ("held") or 409 (changed), and Flagger retries on its next interval. Flagger creates Green pods only after a 200, so no Green pod of an unapproved revision can start through Flagger (E01 race, Kind).

**What the lock binds.** The ledger entry carries the target's namespace and name, the request UID, the release identity (a hash of the canonical pod template and the capacity-relevant Deployment fields) and the policy UID. The lock refuses any template change, deletion or re-creation of that target while the entry is open, so the approved identity cannot drift. A stale approval cannot authorize anything: authorization is `reservation.Authorize` against the ledger and the live revision, never request status (D12).

**What it does not block.** Flagger's own operations on the target are scale-only (`spec.replicas`), which are not evaluated; promotion copies the template into the primary, which is never locked; Flagger's rollback scales the target to zero. Production scaling and recovery touch the primary, pods and HPAs only.

**Bypass routes, and what closes each.**

| Route | Closed by |
|---|---|
| direct `kubectl` update, `set env`, `rollout restart`, `apply`, `replace` | `revision-lock` (E07) |
| FluxCD or any GitOps controller applying a new revision | `revision-lock`; Flux retries until the release ends, then applies (E02, E03) |
| pod-template label or annotation change | `revision-lock` compares the whole template (E08) |
| Deployment metadata labels or annotations (do not start pods) | not guarded by design; cannot change the revision |
| delete and re-create the target | `revision-lock` covers DELETE and CREATE |
| concurrent writers racing the approval | gate re-read after confirmation (E09, E01 race) |
| forging request or ledger status | `status-integrity`, RBAC (E16, C25) |
| a manufactured Flagger-sourced ReleaseRequest | `status-integrity`; the gate also refuses names it did not create (D29) |
| removing the gate hooks from the Canary | `require-gate` (E16) |
| a forged gate call | caller verification and NetworkPolicy (§5) |
| relabelling the namespace out of the policy | not prevented; needs namespace update rights (cluster administration). Existing locks stay, because the lock reads every ledger regardless of selectors |
| a Deployment with no Canary and no request in an enforced namespace | **not closed**: such a workload is unmanaged (R17). Direct ReleaseRequests are advisory |

## 4. Audit mode lifecycle (D38)

Audit requests never write ledger entries, so nothing is locked and nothing is reserved. Phase D left a Flagger audit request `Approved` forever. Phase E records the real outcome:
- `Approved` → `Deploying` when the Canary starts analysing after the request was created (or, for direct requests, when the rollout starts);
- `Deploying` → `Completed` (`CanarySucceeded`) or `Failed` (`CanaryFailed`) from a terminal Canary phase newer than the request (D31's rule); direct requests complete when the rollout finishes;
- a request whose revision was replaced mid-rollout ends `Superseded`.

The status is derived from live Canary and Deployment state on every reconcile, so a restart resumes where it stopped (E21).

## 5. Gate security (D39)

Flagger 1.45.0 webhooks carry only a URL, a timeout and metadata: no headers, no client certificates, no tokens. Application-level authentication of the caller therefore has to come from the network and live cluster state.

1. **NetworkPolicy** (chart, on by default): ingress to the gate port only from pods matching the Flagger selector in the Flagger namespace. Health probes come from the kubelet on the node. Enforcement depends on the CNI; the Kind tests prove it with traffic for kindnet (E15), not with the manifest.
2. **Caller verification** (on by default): for every call, the gate reads pods (uncached) and requires that the connection's source IP belongs to a Running, non-terminating, non-hostNetwork pod in the Flagger namespace that matches the selector and runs as the Flagger ServiceAccount. Otherwise 403, before the payload is read. This is as strong as the CNI's protection against IP spoofing; it is not cryptographic authentication.
3. **Answers come from live state, not from the payload.** The payload only names a canary. The revision is the live target template; approval is the ledger; a replayed or stale payload can only make CapacityOps evaluate the current state (E16). One exception was found on Kind and fixed: a replayed `confirm-rollout` for the revision Flagger had just promoted used to open a new attempt, with a reservation and a lock, for a rollout that would never start. Flagger calls `confirm-rollout` only for a target that differs from its last applied spec, so when the live revision's request is the latest promotion and `status.lastAppliedSpec` equals `status.lastPromotedSpec`, the gate now answers 409 and creates nothing. A rollback to that revision after a failed later revision still gets a new attempt (envtest E16; Kind E16.3/E16.4). The `rollback` hook answers 200 only for a definite enforce-mode refusal of the running revision.
4. **Approval status cannot be manufactured** (`status-integrity`), and **the gate cannot be removed from enforced Canaries** (`require-gate`).

The gate is a ClusterIP Service, never exposed outside the cluster. TLS between Flagger and the gate is not configured: inside the cluster the payload carries no secrets, and the answer is bound to live state.

### Threat model

| Threat | Actor | Mitigation | Residual |
|---|---|---|---|
| Forged approval call | any pod | NetworkPolicy; caller verification (403); answers from live state | a pod that can run as Flagger's ServiceAccount in Flagger's namespace is trusted (as trusted as Flagger itself) |
| Replayed or stale payload | Flagger or a verified caller | the payload's checksum and phase are not trusted; live revision and ledger decide; a replay for the just-promoted revision gets 409 | a verified caller can still trigger a fresh evaluation of the live revision, which is what Flagger itself would do |
| Abort a healthy rollout through `rollback` | any caller | 200 only for a definite enforce-mode refusal of the running revision | none known |
| Manufacture approval or ledger status | user with broad RBAC | `status-integrity` policy; RBAC; `Authorize` reads only the ledger | cluster-admin can remove the policies (documented) |
| Change a reserved revision | user, GitOps controller | `revision-lock` | multi-API-server informer lag (R31), narrowed by the probe and the re-read |
| Remove the gate from a Canary | Canary editor | `require-gate` | none in enforce namespaces |
| Self-grant break-glass | policy editor | `breakglass` policy: `requestedBy` = caller and RBAC on `breakglasses` | a user granted `breakglasses` is trusted for the namespaces of the grant |
| Permanent bypass | anyone | grants expire within 24 h of first observation; edited grants become Invalid | an expired grant still unlocks while CapacityOps is down (R33) |
| CapacityOps outage blocks production | — | only template changes of reserved targets and Canary gate removal are guarded; scaling, pods and recovery never are | new releases wait (fail closed) |
| Denial of service on the gate | in-cluster pods | NetworkPolicy; `--gate-max-in-flight` (503 when busy) | — |

## 6. Break-glass (D40) and recovery runbook

A grant is an entry in `CapacityPolicy.spec.breakGlass` (at most 16):

```yaml
spec:
  breakGlass:
    - name: inc-4711                 # DNS label, unique in the policy
      namespace: shop                # required scope
      workload: checkout             # optional: one Deployment; empty means the whole namespace
      reason: "INC-4711: hotfix for checkout 500s, approved by on-call lead"   # 10-1024 characters
      requestedBy: jane@example.com  # must equal the caller's user name
      expiresAt: "2026-12-13T18:00:00Z"
```

**Authorization.** The `breakglass` admission policy admits an added or changed grant only if `requestedBy` is the caller's user name and the caller may `create` the virtual resource `breakglasses.capacity.capacityops.io` in the grant's namespace. Bind the chart's `<release>-breakglass` ClusterRole with a RoleBinding in each namespace your on-call staff may unlock; they also need `patch` on `capacitypolicies`. An ordinary annotation on a workload unlocks nothing (E18).

**Lifetime.** The operator records each grant in `status.breakGlass` as `Active`, `Expired` or `Invalid` and emits `BreakGlassActive`, `BreakGlassExpired`, `BreakGlassInvalid`, `BreakGlassRemoved` and `BreakGlassUsed` events. A grant whose `expiresAt` is more than 24 h after first observation, or that is edited after it was observed, becomes `Invalid`. Expired and Invalid are final. The admission policies honour a grant unless its status says Expired or Invalid, so a grant works while CapacityOps is down (R33: it also stays usable past `expiresAt` until CapacityOps returns).

**What a grant does and does not do.** It lifts the revision lock and the gate requirement for its scope. It does not release reservations, approve releases or unlock other namespaces or workloads. A release whose target is changed under a grant is superseded and its reservation is released only once its pods are gone (`ReleaseSafe`). The API server's audit log records the grant used for each admitted change (`break-glass` audit annotation) when audit logging is enabled.

**Runbook: ship a fix while a release holds the lock.**
1. Confirm the lock is the blocker: the API server message names the policy and says "CapacityOps revision lock".
2. Prefer ending the release: let Flagger finish it, or let its analysis fail (Flagger then rolls back and the lock lifts once Green is gone). For a direct request, cancel it (`kubectl -n <ns> patch releaserequest <name> --type merge -p '{"spec":{"cancel":true}}'`).
3. If the fix cannot wait, add a grant as yourself (above), with the narrowest scope and the shortest expiry.
4. Apply the fix (kubectl or your GitOps pipeline). If Flagger manages the workload, the fix is a new revision: it goes through the gate normally.
5. Remove the grant when done (`kubectl patch capacitypolicy <policy> --type json -p '[{"op":"remove","path":"/spec/breakGlass/<index>"}]'`).

**Runbook: CapacityOps is down.** Running production is unaffected (scaling, recovery, primary rollbacks all work: E11). New Flagger releases wait. Template changes of reserved targets stay refused. To ship anyway, use a grant (step 3), or remove the chart's admission policies (`helm upgrade --set admission.enabled=false`), which removes every guardrail at once.

**Runbook: production needs capacity that a reservation holds.** CapacityOps never blocks pods or scaling; a reservation holds no quota. If quota itself is exhausted, recovery competes with every other pod under Kubernetes quota rules (E27). Free quota by ending or rolling back the release, or raise the quota.

## 7. High availability (D42)

- The chart runs two replicas with leader election. Controllers run on the leader; the gate runs on every replica behind the Service.
- Correctness never depends on leadership: every ledger write is a compare-and-swap on `resourceVersion` (D12). Two replicas answering concurrent gate calls cannot double-book (E13).
- The Deployment rolls with `maxUnavailable: 0`; a PodDisruptionBudget (`maxUnavailable: 1`) keeps one replica during voluntary disruptions; topology spread is soft (`ScheduleAnyway`) so a one-node cluster still schedules both replicas.
- Leader loss: controller-runtime exits on lost leadership; the pod restarts and another replica takes the Lease. Reservations are in the API server and survive (E12).
- Kubernetes API unavailable: decisions fail (503, "no rollback"), nothing is approved; the admission policies are in the API server and come back with it (API outage test).
- Resources: requests 10m CPU and 64 Mi, limits 500m and 256 Mi per replica.

## 8. Helm chart

`charts/capacityops` (chart 0.5.0, `kubeVersion: >=1.30.0-0` because ValidatingAdmissionPolicy is GA in 1.30). Configurable: replicas, image repository, tag or digest, pull policy, resources, security contexts, ServiceAccount, RBAC, leader election, logging, gate (port, concurrency, caller verification), NetworkPolicy, PDB, topology spread, node selector, tolerations, affinity, priority class, probes, metrics, and each admission policy (`admission.*`).

**Secure defaults.** Non-root (`runAsNonRoot`, no fixed `runAsUser`, so OpenShift's restricted SCC can assign an arbitrary UID), read-only root file system, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, no host namespaces, no service account token use beyond the API.

**CRD lifecycle.** The two CRDs are chart templates (not `crds/`), so `helm upgrade` upgrades them, and they carry `helm.sh/resource-policy: keep`, so `helm uninstall` never deletes them and never deletes ReleaseRequests or ledgers. CRD changes stay additive within `v1alpha1`; a breaking change needs a new version with conversion (architecture CAP-49). `crds.install: false` lets a platform team manage CRDs separately.

**Safe uninstall during active releases.**
1. `kubectl get releaserequests -A` and `kubectl get capacitypolicies` (`RESERVATIONS` column): see what is open.
2. Optional: let active releases finish, so Flagger does not wait on a gate that is going away.
3. `helm uninstall capacityops -n capacityops-system`. The admission policies and bindings are chart objects and are deleted with it: nothing is left that could block production (E25). Flagger Canaries that still call the gate will wait at `confirm-rollout`; remove the hooks or reinstall.
4. CRDs, policies, requests and ledgers remain. To remove CapacityOps completely, delete the CapacityPolicies first while the operator still runs (it removes its finalizer), then the CRDs. Deleting a policy without the operator leaves its finalizer (architecture R21, §6.9).

Reinstalling resumes from the ledger (E25).

## 9. Image

- One multi-stage Dockerfile; base images pinned by multi-platform digest; the builder cross-compiles (`--platform=$BUILDPLATFORM`), so the arm64 image builds without emulation. Runtime image: distroless static, non-root.
- CI builds `linux/amd64` and `linux/arm64` into one OCI image index (an archive, not pushed), exports per-platform archives with the same config digests, generates SPDX SBOMs (syft 1.57.2) and scans them (grype 0.122.1; the job fails on fixable High or Critical findings).
- Runtime verification: each platform's image is started on a Kind node of that architecture (GitHub-hosted `ubuntu-latest` and `ubuntu-24.04-arm`), installed with the chart, and must approve a direct ReleaseRequest and enforce its lock (E28, E29). Cross-compilation alone is not counted as verification.
- **Signing: evaluated, not done.** Keyless cosign signing needs a published image and `id-token: write`; nothing is published until the owner approves releases. The plan: sign the index digest with GitHub OIDC keyless signing and attach the SBOM as an attestation when publishing is approved.
- Nothing is published to a registry in Phase E.

## 10. OpenShift readiness

Kept: no fixed UID, no host access, no OpenShift API dependency; the admission policies are standard `admissionregistration.k8s.io/v1`; the image builds from overridable base images (disconnected mirrors). Not done: ClusterResourceQuota, SCC-specific testing, OpenShift GitOps testing. The revision lock reads every ledger regardless of namespace, so it already works for future multi-namespace quota domains.

## 11. Results

RESULTS_SECTION
