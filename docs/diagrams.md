# Diagrams: v1.0.0-alpha.1

These diagrams show the architecture **as implemented in v1.0.0-alpha.1**. Nothing planned or unreleased is drawn as implemented. The formulas and protocols behind them are in [architecture.md](architecture.md).

## A. High-level architecture

```mermaid
flowchart TB
  dev[Developer] -->|commit| git[(Git repository)]
  git --> gitops[GitOps controller<br/>e.g. Flux]
  gitops -->|applies new pod template| target[Target Deployment<br/>Green]

  subgraph cluster[Kubernetes cluster]
    flagger[Flagger 1.45.0<br/>Blue/Green]
    subgraph cops[CapacityOps operator, one replica]
      gate[Gate HTTP server<br/>ClusterIP, in-cluster only]
      rrc[ReleaseRequest controller]
      pc[CapacityPolicy controller<br/>ledger sweeper]
      engine[Capacity engine<br/>pure, deterministic]
      stor[Storage preflight<br/>pure, read-only]
    end
    api[(Kubernetes API server)]
    cp[CapacityPolicy<br/>spec + status ledger]
    rr[ReleaseRequest<br/>one per revision]
    rq[ResourceQuota, LimitRange]
    hpa[Production HPA]
    prim[Primary Deployment<br/>production]
    pv[PVC, PV, StorageClass]
  end

  flagger -->|confirm-rollout<br/>confirm-promotion<br/>rollback| gate
  gate -->|creates or reads| rr
  gate -->|answers from| cp
  rrc --> engine
  rrc --> stor
  rrc -->|compare-and-swap<br/>on resourceVersion| cp
  rrc -->|status, Events| rr
  pc --> cp
  engine -.reads.-> rq
  engine -.reads.-> hpa
  engine -.reads.-> prim
  stor -.reads.-> pv
  flagger -->|scales Green only after 200| target
  flagger -->|promotes| prim
  hpa -->|scales, independent of CapacityOps| prim
  api --- cp & rr & rq & hpa & prim & pv
```

Reads go through an uncached API reader for decisions; the informer cache only triggers reconciles. The operator has no write access to workloads, pods, quotas or storage.

## B. Release lifecycle

`ReleaseRequest` phases, as enforced by `legalTransitions` in the controller. Terminal phases never change.

```mermaid
stateDiagram-v2
  [*] --> Requested: gate or user creates the request
  Requested --> Queued: does not fit, or storage conflict (enforce)
  Requested --> Approved: fits; ledger entry written (Reserved)
  Queued --> Approved: capacity returns; re-evaluated automatically
  Queued --> Failed: queueTimeout
  Approved --> Queued: no longer fits before Green starts (revoked)
  Approved --> Expired: approvalTTL, unclaimed
  Approved --> Deploying: Flagger starts Green (entry Active)
  Deploying --> Completed: promoted and old pods gone (entry removed)
  Deploying --> Failed: Flagger rolled back and Green gone (entry removed)
  Deploying --> Superseded: target changed to a new revision
  Requested --> Cancelled
  Queued --> Cancelled
  Approved --> Cancelled
  Deploying --> Cancelled
  Completed --> [*]
  Failed --> [*]
  Expired --> [*]
  Cancelled --> [*]
  Superseded --> [*]
```

The ledger entry moves `Reserved` → `Active` → `Releasing` and is removed only when the release's pods are gone (`ReleaseSafe`). An `Active` entry never expires by time. Audit mode writes no ledger entry and never blocks.

How one release moves through Flagger and CapacityOps (enforce mode):

```mermaid
sequenceDiagram
  participant G as GitOps / user
  participant F as Flagger
  participant C as CapacityOps
  participant K as Kubernetes API
  G->>K: new pod template on the target
  F->>C: confirm-rollout
  C->>K: identity = hash of live template; create/get ReleaseRequest
  C->>K: read quotas, LimitRanges, pods, ReplicaSets, HPA, PVCs (uncached)
  C->>C: peak demand over Green, promotion, rollback, cleanup<br/>+ protected HPA headroom + other reservations
  alt fits every quota and storage is safe
    C->>K: CAS ledger write (Reserved), status Approved
    C-->>F: 200
    F->>K: scale Green, run analysis
    F->>C: confirm-promotion
    C-->>F: 200 if promotion still fits, else held
    F->>K: promote: primary updated, Green scaled to 0
    C->>K: entry removed when old pods are gone; Completed
  else does not fit
    C->>K: status Queued + reason
    C-->>F: 403; Flagger stays Waiting, retries every interval
  end
```

## C. Production protection under quota

The measured scenario from [benchmarks.md](benchmarks.md): a 250m CPU quota, production at 2 × 50m with an HPA up to 5, and a 2-pod Green.

```mermaid
sequenceDiagram
  participant F as Flagger
  participant Q as Quota admission
  participant H as Production HPA
  Note over F,H: Without CapacityOps
  F->>Q: create 2 Green pods (100m)
  Q-->>F: admitted: 200m of 250m used
  H->>Q: load arrives, create 3 production pods
  Q-->>H: 1 admitted, 2 refused (exceeded quota)
  Note over H: production stuck at 3 of 5 for 120 s,<br/>16 FailedCreate, release fails
```

```mermaid
sequenceDiagram
  participant F as Flagger
  participant C as CapacityOps
  participant Q as Quota admission
  participant H as Production HPA
  Note over F,H: With CapacityOps (enforce, NextScaleUp)
  F->>C: confirm-rollout
  C-->>F: 403 Queued: needs 350m, 0 left after 100m used and 150m protected
  Note over F: Green stays at 0
  H->>Q: load arrives, create 3 production pods
  Q-->>H: all admitted
  Note over H: production 5 of 5 within one 5 s sample, 0 FailedCreate
  Note over C: quota raised later: release approved, promoted, reservation removed
```

## D. Admission and revision locking

Not part of v1.0.0-alpha.1. A revision pushed mid-rollout is not re-gated (KNOWN_ISSUES KI-3); an admission-level lock exists only on the unreleased development branch.

## E. Persistent storage conflict detection

```mermaid
flowchart TD
  start[Release pod template] --> vols{Mounts a PVC?}
  vols -- no --> na[NotApplicable: passes]
  vols -- yes --> resolve[Resolve PVC → bound PV → backing volume identity<br/>CSI driver + volumeHandle, hashed]
  resolve -- identity unknown --> unknown[Unknown: blocks in enforce]
  resolve --> users[Find running and terminating pods<br/>using the same identity, any claim name,<br/>StatefulSet pods included]
  users -- none --> safe[Safe: passes]
  users -- some --> mode{Access mode and<br/>read-only on both sides}
  mode -- RWOP, or RWO / RWX with a writer --> conflict[Conflict: queued in enforce,<br/>Event in audit]
  mode -- read-only sharing the mode allows --> safe
  mode -- cannot tell --> unknown
```

Only `Safe` and `NotApplicable` pass. The check is API-level: it does not verify CSI driver behaviour, attachment or topology (KNOWN_ISSUES KI-5), and it knows nothing about application data (KI-19).
