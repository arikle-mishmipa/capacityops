# Phase 1 results: Flagger alone under namespace quota

CapacityOps is **not** involved here. These are measurements of Flagger 1.45.0 (Blue/Green, `kubernetes` provider) so that CapacityOps is designed against real behaviour.

- Measured 2026-12-09 (timestamps in the evidence are UTC) on a one-node Kind cluster, Kubernetes v1.34.0, Mac arm64.
- Application: Podinfo 6.17.0, each pod requests 100m CPU. The experiments tighten only `requests.cpu`; the node has 10 allocatable CPUs, so quota is always the limit.
- Analysis `interval: 10s`; `progressDeadlineSeconds: 60` unless stated.
- Reproduce: [lab/kind](../../../lab/kind/README.md).

## How much to trust this

E1–E13 were run on one cluster, then again on a freshly created one. [verify.py](../../../lab/kind/verify.py) asserts each finding from the captured data. Its checks were written after the first run, so the second run is the real reproduction: **37/37 passed**. E14 was run once (5/5). Output: [verify-output.txt](verify-output.txt). Timings and evidence files come from the second cluster; E7 was rerun there after its script was changed to exit cleanly on the expected stall.

## Flagger alone with insufficient quota (the "before" picture)

| Measure | Observed (E2: 3 production replicas, quota fits 2 more pods) |
|---|---|
| Green pods wanted / created | 3 / **2** |
| Refused pod creations (`FailedCreate … exceeded quota`) | 14 attempts |
| Quota consumption | 300m → **500m of 500m** (full) |
| Rollout status | no analysis ran; `Failed` after 60s (the progress deadline) |
| Quota released | 3s after `Failed` |
| Impact on production HPA | see below |

### Impact on the production HPA (E3)

HPA `min 2, max 4`, CPU load on the production pods, so the HPA asks for 4.

| Case | Free after Green | Production result | Rollout result |
|---|---|---|---|
| a: no rollout | n/a | 4/4 ready **2s** after the HPA rescale | n/a |
| b: Green running | 1 pod | **stuck at 3/4** for the whole 3-minute observation | **frozen** in `Progressing` |
| c: Green running | 0 pods | stuck at 2/4; 4/4 only **84s** later (104s in run 1) | `Failed` after 60s |

Case b is a deadlock. Flagger halts analysis while the primary is not fully updated (`3 out of 4 new replicas have been updated`, 16 times). The primary still counts as "available" within `maxUnavailable`, so the halt never times out, and Green keeps the quota production is waiting for. Nothing in the code path would end it.

## Findings by experiment

| # | Question | Result | Evidence |
|---|---|---|---|
| E1 | Healthy rollout | `Progressing` → `Promoting` → `Finalising` → `Succeeded`. Quota peaked at **600m** with 2 replicas (200m baseline + 200m Green + 200m new primary pods). | [e01](evidence/e01-baseline/timeline.txt) |
| E2 | Partial Green | above | [e02](evidence/e02-partial-green/timeline.txt) |
| E3 | HPA contention | above | [a](evidence/e03a-hpa-control/timeline.txt) · [b](evidence/e03b-hpa-one-slot/timeline.txt) · [c](evidence/e03c-hpa-no-slot/timeline.txt) |
| E4 | Gate returns 403 | `Waiting`; Green stays at 0 replicas; quota untouched | [e04](evidence/e04-gate/timeline.txt) |
| E5 | Retries past the progress deadline | 25 refused calls over 240s, 9.8–10.2s apart; no rollback although the deadline is 60s; only one `Halt` event | same |
| E6 | Quota restored, gate returns 200 | approved on the next tick, 3 Green pods, `Succeeded` | same |
| E7 | Bigger revision pushed mid-rollout while the gate would refuse | **gate not called again**; unapproved 300m Green pods created; promotion then stalled on quota | [e07](evidence/e07-midflight-revision/timeline.txt) |
| E8 | Green replica count | see below | [a](evidence/e08a-no-hpa/timeline.txt) · [b](evidence/e08b-hpa-min1/timeline.txt) · [d](evidence/e08d-manifest-replicas/timeline.txt) |
| E9 | Rollback on failed checks | `Failed` after 2 failed checks; Green removed; quota released 3s later | [e09](evidence/e09-rollback/timeline.txt) |
| E10 | Green fits, promotion does not | **promotion fails and Green keeps running** | [b](evidence/e10b-no-surge-room-default/timeline.txt) · [c](evidence/e10c-no-surge-room-maxunavailable0/timeline.txt) · [d](evidence/e10d-peak-maxsurge100/timeline.txt) |
| E11 | Gate unreachable | held in `Waiting` with Green at 0 for 90s; resumed 8s after it came back | [e11](evidence/e11-webhook-unavailable/timeline.txt) |
| E12 | Quota vs node capacity | see below | [e12](evidence/e12-node-vs-quota/result.txt) |
| E13 | Can the HPA grow Green during analysis? | yes: 1 → 4 in 29s under load | [e13](evidence/e13-green-hpa-growth/timeline.txt) |
| E14 | Can other hooks close the gaps? | `rollback` → 200 aborted an in-flight revision; `confirm-promotion` → 403 held promotion with no pod attempted, then succeeded after release | [a](evidence/e14a-rollback-hook/timeline.txt) · [b](evidence/e14b-confirm-promotion-hold/timeline.txt) |

### Webhook payload and checksum

```json
{"name": "podinfo", "namespace": "lab", "phase": "Initialized", "checksum": "578c8ff7f7"}
```

`event` hooks add `metadata.eventMessage`, `eventType` and `timestamp`. All calls are in each experiment's `hooks.jsonl`.

| Situation | `confirm-rollout` checksum | Later hooks of the same release |
|---|---|---|
| first release (rev-b) | `578c8ff7f7` = rev-a, **the previous one** | `d55747d47` |
| next release (rev-c) | `d55747d47` = rev-b, **the previous one** | `6d8fc9b66c` |
| revision changed from b to c while `Waiting` | stays `578c8ff7f7` | `6d8fc9b66c` after approval |
| release following a `Failed` one | `6d8fc9b66c` = **the new one** | not run |

`phase` in the gate payload is the phase *before* the call (`Initialized`, `Succeeded`, `Failed`, then `Waiting`). `confirm-promotion` always sends `Progressing` and, while refused, is called every second interval (20s).

### Green replica count

| Configuration | Production | Green after approval |
|---|---|---|
| no HPA, production scaled to 3 by hand (manifest said 2) | 3 | **3** (live production) |
| HPA `minReplicas: 1`, production at 3 | 3 | **1**, then free to grow to `maxReplicas` (E13) |
| HPA `minReplicas: 2` (E3) | 2 | **2** |
| manifest re-applied with `replicas: 2`, gate refusing | 2 | **2 pods running before the gate was even called** |

Source (`ScaleFromZero`): the target's own `replicas` if above 0; else, without an HPA, the primary's replicas; else the HPA `minReplicas` (at least 1).

### Promotion and peak consumption

| Case | Production / strategy | Quota | Result |
|---|---|---|---|
| E1 | 2, 25%/25% | generous | peak = baseline + Green + 2 new = 600m |
| E4 | 3, 25%/25% | generous | peak 900m = 300 + 300 + 300 |
| E8b | 3 (Green 1), 25%/25% | generous | peak 700m = 300 + 100 + 300 |
| E10d | 2, `maxSurge 100%` | generous | peak 600m |
| E10b | 4, 25%/25% | exactly baseline + Green | `Failed` after 110s; primary **3/4 ready, versions mixed**; 4 Green pods still running |
| E10c | 2, `maxSurge 1, maxUnavailable 0` | exactly baseline + Green | `Failed` after 100s; primary not updated; Green still running |

The peak exceeds `maxSurge` because terminating pods stay charged to quota while the Deployment controller already counts them as gone.

E10b was expected to succeed by removing old pods first, and did not. After repeated refusals the ReplicaSet controller retries with exponential backoff. In run 1 the controller-manager log showed the gaps doubling (0.08, 0.32, 0.64, 1.28, 2.57s); the last attempt came 3s before a slot freed, and no further attempt was logged while it stayed free.

With 2 replicas, the default `maxUnavailable: 25%` rounds down to 0, so the surge pod is mandatory.

### Quota rejection is not node shortage

| | Namespace quota | Node capacity |
|---|---|---|
| Pod object | **none created** | exists, `Pending` |
| Event | `FailedCreate` on the ReplicaSet: `exceeded quota` | `FailedScheduling` on the Pod: `Insufficient cpu` |
| Would adding nodes help? | no | yes |

## Where reality differed from documentation or our Phase 0 assumptions

| Expected | Observed |
|---|---|
| (Phase 0 design) the gate `checksum` identifies the release | it usually identifies the previous one |
| (Phase 0) promotion needs `maxSurge` extra pods | it can reach the full production size |
| (Phase 0) Green size = production replicas | only without an HPA |
| (Phase 0) a new revision supersedes through the webhook | no new gate call mid-rollout; unchanged payload while waiting |
| Flagger docs: `rollback` hooks are evaluated while `Waiting` | never called in `Waiting` (only `Progressing` seen) |
| Flagger docs: a non-2xx status fails the hook | the code also rejects 203–299 (source reading, not tested) |
| (Phase 1 prediction) E10b succeeds via `maxUnavailable` | fails because of retry backoff |

## Not covered

- Only `requests.cpu` was constrained. Memory, limits, pod-count and multiple quotas are Phase 2 and 4 tests.
- No traffic, mesh or metric analysis. Load was a busy loop inside pods.
- ConfigMap or Secret driven releases (`trackedConfigs`) were not exercised.
- One small single-container app on one node. Timings will differ on real clusters.
