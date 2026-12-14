# Design decisions

The project records each architectural decision as a numbered entry (D1, D2, …) in [architecture §9](../architecture.md#9-key-decisions), with its evidence and the decisions it supersedes. This page is an index; the architecture document is authoritative. Decision numbers are permanent and never reused.

Decisions D37 and later belong to unreleased development work and are not part of v1.0.0-alpha.1.

| ID | Decision (summary) | Status |
|---|---|---|
| [D1](../architecture.md#9-key-decisions) | Gate via Flagger `confirm-rollout`, not a mutating webhook on pods | in force |
| [D2](../architecture.md#9-key-decisions) | Decisions only in the leader, per-namespace mutex, uncached reads | Superseded for correctness by D12 |
| [D3](../architecture.md#9-key-decisions) | Reservation stored in RR status, outstanding = required − consumed | Superseded by D12 |
| [D4](../architecture.md#9-key-decisions) | Scoped quotas → Unsupported in v1alpha1 | Revised by D16 |
| [D5](../architecture.md#9-key-decisions) | No pod watch; quota `status.used` + periodic requeue | in force |
| [D6](../architecture.md#9-key-decisions) | Policy conflict → Unsupported | Revised by D15 |
| [D7](../architecture.md#9-key-decisions) | Go toolchain pinned to 1.27.4 (`go 1.26.0` minimum); golangci-lint v2.15.0 | in force |
| [D8](../architecture.md#9-key-decisions) | Own revision hash, not Flagger's checksum | Refined by D20 |
| [D9](../architecture.md#9-key-decisions) | `S = N_p × P_new`; `N_g` = HPA `maxReplicas` when autoscaled | Revised by D14 |
| [D10](../architecture.md#9-key-decisions) | Audit mode needs no gate webhook | in force |
| [D11](../architecture.md#9-key-decisions) | Block or abort an incompatible new revision during an active rollout (enforce mode), through the Flagger `rollback` hook, and never by touching… | in force |
| [D12](../architecture.md#9-key-decisions) | `CapacityPolicy.status` is the authoritative reservation ledger | in force |
| [D13](../architecture.md#9-key-decisions) | Keep exactly two CRDs for the MVP | in force |
| [D14](../architecture.md#9-key-decisions) | Production HPA protection is a policy: `NextScaleUp` (default), `MaxReplicas`, `FixedReplicas`, `Percentage`, or `None` | in force |
| [D15](../architecture.md#9-key-decisions) | A namespace is bound to exactly one CapacityPolicy in the MVP, but the engine works on platform-neutral *constraint domains* that may span… | in force |
| [D16](../architecture.md#9-key-decisions) | Quota scopes the engine can model are evaluated (`Terminating`, `NotTerminating`, `BestEffort`, `NotBestEffort`, `PriorityClass`,… | in force |
| [D17](../architecture.md#9-key-decisions) | Placeholder pods are not implemented | in force |
| [D18](../architecture.md#9-key-decisions) | Calculation, logical reservation, admission validation and enforcement are separate layers | in force |
| [D19](../architecture.md#9-key-decisions) | Kind-based integration tests run in GitHub Actions, with explicit limits on resources, concurrency and run time, not on the shared development machine | in force |
| [D20](../architecture.md#9-key-decisions) | Release identity is deterministic and computed by CapacityOps from the canonical workload specification (pod template, strategy, replica field,… | in force |
| [D21](../architecture.md#9-key-decisions) | One policy per namespace is enforced by protocol, not by the schema | in force |
| [D22](../architecture.md#9-key-decisions) | Entry states `Reserved` → `Active` → `Releasing` | in force |
| [D23](../architecture.md#9-key-decisions) | No finalizer on ReleaseRequests | in force |
| [D24](../architecture.md#9-key-decisions) | Strict FIFO per namespace, no backfill, ties broken by name and UID | in force |
| [D25](../architecture.md#9-key-decisions) | Only planned pods offset a reservation (`attributablePods`) | in force |
| [D26](../architecture.md#9-key-decisions) | Audit mode writes no ledger entry and no finalizer | in force |
| [D27](../architecture.md#9-key-decisions) | Completion rule for direct requests (§4) | in force |
| [D28](../architecture.md#9-key-decisions) | The sweeper writes all changes of one pass in one CAS (`Store.ApplyAll`, existing entries only) | in force |
| [D29](../architecture.md#9-key-decisions) | The gate creates the ReleaseRequest itself (operator gains `create` on `releaserequests`), named deterministically from the canary, the live… | in force |
| [D30](../architecture.md#9-key-decisions) | The Canary is read, not watched, through the uncached reader on each reconcile and gate call; Flagger requests are re-checked every 5 s only while… | in force |
| [D31](../architecture.md#9-key-decisions) | A terminal Canary phase counts only if it is newer than the ledger entry | in force |
| [D32](../architecture.md#9-key-decisions) | Promoted primary pods are attributed by ReplicaSet creation time (≥ the claim time, truncated to seconds), up to the planned count | in force |
| [D33](../architecture.md#9-key-decisions) | The gate runs on every replica; `rollback` answers 200 only for a definite, enforce-mode refusal of the running revision | in force |
| [D34](../architecture.md#9-key-decisions) | Storage preflight is a separate pure check, combined after capacity, with its own result in `status.storage` and in the ledger evidence | in force |
| [D35](../architecture.md#9-key-decisions) | Storage identity is the backing volume, not the claim name; volume handles are hashed before they are stored | in force |
| [D36](../architecture.md#9-key-decisions) | The rollback lever covers mid-rollout revisions whose Green becomes ready (refused for storage, policy or capacity reasons that quota admission… | in force |

Related records:
- [Risks R1–R30](../architecture.md#10-risks) and the public [known-issues register](../../KNOWN_ISSUES.md).
- [Architecture review (December 2026)](../reviews/architecture-review-2026-12.md): why the roadmap was reorganised into phases A–G.
- [Phase 1 experiments](../experiments/phase1/README.md): measured Flagger behaviour that several decisions rest on.
