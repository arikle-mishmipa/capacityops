# Troubleshooting and recovery

Start with the request; it explains itself:

```bash
kubectl get releaserequests -n <namespace> -o wide   # phase, decision, limit, storage, queue position, reason
kubectl describe releaserequest <name> -n <namespace> # conditions, per-quota numbers, Events
kubectl get capacitypolicies                         # mode, governed namespaces, reservations
kubectl -n capacityops-system logs deploy/capacityops-controller-manager
```

The `Decision` column is one of `Fits`, `Insufficient`, `Unsafe` (storage), `Unknown` or `Unsupported`. Only `Fits` can be approved; in enforce mode the other four hold the release.

## A release is waiting

| Reason code | What it means | What to do |
|---|---|---|
| `InsufficientQuota` | the release's peak demand plus protected HPA headroom and other reservations does not fit a quota; the message names the quota, resource and numbers | wait (the request is re-evaluated automatically when quota, usage or reservations change), raise the quota, or lower `hpaProtection` |
| `QueuedBehind` | another request is ahead in this namespace's FIFO queue | wait; `status.queuePosition` shows the position (KNOWN_ISSUES KI-15) |
| `ConcurrencyLimit` | `maxConcurrentRollouts` releases are already active in the namespace | wait, or raise the limit |
| `StorageConflict` | the release's pods would share a writable volume with running pods | see `status.storage`; use separate volumes (KI-5) |
| `AdmissionWouldReject` | quota admission would refuse the pods themselves, for example a container without a CPU request under a CPU quota | fix the pod template |
| `QuotaStatusUnknown` | a quota's `status.hard` has not been synced by the quota controller yet | normally clears within seconds (R10) |
| `UnsupportedConstraint` | a quota scope, pod-level resources or DRA claims the engine cannot model | blocks in enforce mode (KI-11); use audit mode for that namespace |
| `NoPolicy` / `PolicyConflict` | no policy, or more than one policy, selects the namespace | make exactly one policy select it (KI-15) |
| `LedgerFull` | the policy holds the maximum of 256 entries | wait for releases to finish; split namespaces across policies |

Flagger shows the Canary as `Waiting` and calls `confirm-rollout` again every analysis interval. No Green pod is created while it waits.

## A request ended unexpectedly

| Phase / reason | Meaning |
|---|---|
| `Failed` / `QueueTimeout` | queued longer than `queueTimeout`; the next change to the target opens a new request |
| `Expired` / `ApprovalExpired` | approved, but Flagger did not start within `approvalTTL`; an active release never expires |
| `Superseded` | the target changed to a newer revision; the new revision has its own request |
| `Failed` / `CanaryFailed` | Flagger rolled the release back; the reservation is removed once Green's pods are gone |
| `Queued` / `ApprovalRevoked` | an approved but unstarted release no longer fits; it waits again |

## Flagger waits but nothing explains why

- Is the operator running? `kubectl -n capacityops-system get pods`. While it is down, enforce-mode Canaries wait at `confirm-rollout` (KI-8). Running production is unaffected.
- Can Flagger reach the gate? The webhook URL must be `http://capacityops-gate.capacityops-system/gate/<hook>`. A NetworkPolicy of your own may block it.
- Is the namespace governed? `kubectl get ns <namespace> --show-labels` and compare with the policy's `namespaceSelector`.

## Releasing without CapacityOps (emergency)

This release has no break-glass mechanism. To let Flagger proceed without CapacityOps, **remove the three gate webhooks from the Canary**, or switch the policy to `mode: audit`. Flagger then runs as it would without CapacityOps. Re-add the webhooks afterwards. If a GitOps controller manages the Canary, make the change in Git.

## Stuck resources

- **A reservation that should be gone.** Deleting the `ReleaseRequest` removes its unclaimed entry; the policy controller sweeps entries whose request no longer exists. An `Active` entry is removed only when the release's pods are gone, by design.
- **A `CapacityPolicy` stuck in deletion.** Its ledger finalizer is removed by the running operator. If the operator was uninstalled first, remove the finalizer by hand; this drops only logical reservations (architecture §6.9):
  ```bash
  kubectl patch capacitypolicy <name> --type=json -p '[{"op":"remove","path":"/metadata/finalizers"}]'
  ```
- **Leftover audit-mode requests in `Approved`.** Known issue KI-20; delete them.

## Collecting information for a bug report

```bash
kubectl get releaserequests -A -o yaml > releaserequests.yaml
kubectl get capacitypolicies -o yaml > policies.yaml
kubectl get canary -A -o yaml > canaries.yaml
kubectl -n capacityops-system logs deploy/capacityops-controller-manager > capacityops.log
```

Remove anything sensitive before attaching it to an issue.
