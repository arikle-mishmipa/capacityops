# Kind lab: Flagger under namespace quota

A single-node, disposable lab that reproduces how Flagger Blue/Green behaves when a namespace `ResourceQuota` is tight. CapacityOps is **not** installed here yet. Results are in [docs/experiments/phase1](../../docs/experiments/phase1/README.md).

## Requirements

Docker (about 1.5 GB of free memory), `kind` v0.30.0, `kubectl`, `helm`, `python3`.

## Run it

```bash
./lab/kind/up.sh                                # cluster, Flagger 1.45.0, webhook recorder
./lab/kind/experiments/e02-partial-green.sh     # one experiment
./lab/kind/run-all.sh                           # all of them (about 60 minutes) + verify.py
./lab/kind/down.sh                              # delete the cluster and local results
```

Inspect the lab by hand (always name the kubeconfig and context):

```bash
kubectl --kubeconfig lab/kind/out/kubeconfig --context kind-capacityops get canaries,resourcequota -n lab
```

## Safety

The lab writes its own kubeconfig to `lab/kind/out/kubeconfig`. Your default kubeconfig and other clusters are never read or changed. Scripts refuse to run unless the context points at `127.0.0.1`.

## What is installed

| Component | Version | Notes |
|---|---|---|
| Kubernetes (Kind node) | v1.34.0 | one node |
| Flagger | chart and image 1.45.0 | `meshProvider=kubernetes`; **no** Prometheus, Grafana or mesh |
| Podinfo | 6.17.0 | requests 100m CPU / 64Mi per pod |
| `hookrec` | Python 3.13 | lab-only webhook that logs every Flagger call and returns a configurable status |
| Metrics Server | chart 3.14.0 (v0.9.0) | installed and removed by the HPA experiments only |

Every image is pinned by digest in [versions.env](versions.env).

## Experiments

| Script | Question |
|---|---|
| `e01-baseline` | What does a healthy Blue/Green rollout consume, and what do webhooks send? |
| `e02-partial-green` | What happens when only part of Green fits? |
| `e03-hpa-contention` | Can Green take the quota the production HPA needs? |
| `e04-e06-gate` | Does a refusing `confirm-rollout` hold the rollout, for how long, and does it resume? |
| `e07-midflight-revision` | Is a revision pushed mid-rollout gated again? |
| `e08-green-replicas` | How many Green replicas does Flagger create? |
| `e09-rollback` | How fast is quota released after a rollback? |
| `e10-promotion-surge` | What happens when Green fits but promotion does not? |
| `e11-webhook-unavailable` | What if the gate cannot be reached? |
| `e12-node-vs-quota` | Quota rejection versus lack of node capacity |
| `e13-green-hpa-growth` | Can the HPA grow Green during analysis? |
| `e14-gate-levers` | Do the `rollback` and `confirm-promotion` hooks close the gaps found? |

Each run writes `timeline.txt` (merged Kubernetes watches and webhook calls), `summary.txt`, `hooks.jsonl`, `flagger.log` and `final-state.txt` under `lab/kind/out/<experiment>/`.

To simulate load, the HPA experiments run a busy loop inside the target pods with `kubectl exec`, so no load generator consumes quota.
