# Quick start: build, install and see a release held back

This guide installs **CapacityOps v1.0.0-alpha.1** from source on a disposable Kind cluster. It then walks through the production-protection scenario from [benchmarks.md](benchmarks.md): a Blue/Green release that would starve production's HPA is queued, production scales freely, and the release continues automatically once capacity exists.

> **Status of these instructions.** Every command below is one that CI runs (in [`.github/workflows/kind-e2e.yml`](../.github/workflows/kind-e2e.yml), [`tests/kind/run.sh`](../tests/kind/run.sh) and [`tests/kind/hpa.sh`](../tests/kind/hpa.sh)) or one of the lab scripts used in the Phase 1 experiments. The manifests in [`examples/quickstart/`](../examples/quickstart) reproduce the objects that CI creates. However, this page has **not** been executed end to end as written. The fully verified path is the next section.

There is no Helm chart and no published container image in this release ([KNOWN_ISSUES KI-9](../KNOWN_ISSUES.md#ki-9-installation-from-source-only)).

## Option A: run the verified scenarios in GitHub Actions (no local cluster)

1. Fork `arikle-mishmipa/capacityops` on GitHub (GitHub's Terms of Service allow forking a public repository; see [NOTICE.md](../NOTICE.md)).
2. In your fork, open **Actions → Kind e2e → Run workflow**, choose the `v1.0.0-alpha.1` tag (or `main`) and suite `all`, `gate` or `hpa`.
3. Each job creates a one-node Kind cluster on a GitHub-hosted runner, builds CapacityOps from source, installs Flagger 1.45.0, runs the scenarios, uploads the evidence (`kind-e2e-evidence`, `kind-hpa-evidence`) and deletes the cluster. Each job is limited to 30 minutes.

The results table is `results.tsv` (gate scenarios) or `results-hpa.tsv` and `hpa/summary.md` (HPA experiment) inside the artifacts.

## Option B: run it yourself on a disposable Kind cluster

### Prerequisites

| Tool | Version used by CI | Notes |
|---|---|---|
| Docker (or a compatible runtime for Kind) | any recent | enough free memory for one Kind node and the demo pods |
| kind | v0.30.0 | |
| kubectl | v1.34 | |
| helm | v3 or v4 | to install Flagger |
| Go | 1.27.5 | the `go` command downloads it from `go.mod`'s `toolchain` line |
| make, git, python3 | | |

Use a machine or VM where creating a throwaway Kind cluster is acceptable. The lab scripts use their own kubeconfig (`lab/kind/out/kubeconfig`) and never touch your default one.

### 1. Get the source

```bash
git clone https://github.com/arikle-mishmipa/capacityops.git
cd capacityops
git checkout v1.0.0-alpha.1
```

### 2. Create the cluster and install Flagger

```bash
./lab/kind/up.sh
export KUBECONFIG="$PWD/lab/kind/out/kubeconfig"
kubectl config use-context kind-capacityops     # only inside this kubeconfig
```

`up.sh` creates the one-node Kind cluster `capacityops` with the pinned node image, installs Flagger 1.45.0 (`meshProvider=kubernetes`, no Prometheus; chart checksum verified) and a small webhook recorder used by the lab experiments.

### 3. Build and install CapacityOps

```bash
docker build -t capacityops:dev .
kind load docker-image capacityops:dev --name capacityops

make kustomize
bin/kustomize build config/default \
  | sed 's#image: controller:latest#image: capacityops:dev#' \
  | kubectl apply --server-side -f -
kubectl -n capacityops-system rollout status deploy/capacityops-controller-manager --timeout=180s
```

This installs the two CRDs, the operator (one replica) and the in-cluster gate Service `capacityops-gate.capacityops-system`.

### 4. Install metrics-server (needed for the HPA)

```bash
source lab/kind/versions.env
helm upgrade --install metrics-server metrics-server \
  --repo https://kubernetes-sigs.github.io/metrics-server/ --version "$METRICS_SERVER_CHART_VERSION" \
  --namespace kube-system --set image.tag="$METRICS_SERVER_IMAGE_TAG" \
  --set 'args={--kubelet-insecure-tls}' --wait --timeout 5m
```

`--kubelet-insecure-tls` is for Kind only.

### 5. Deploy the policy and the production application

```bash
kubectl apply -f examples/quickstart/01-policy.yaml
kubectl apply -f examples/quickstart/02-app.yaml
kubectl -n shop get canary podinfo -w        # wait for Initialized, then Ctrl-C
```

The namespace `shop` has a CPU quota of 250m. Production (`podinfo-primary`, created by Flagger) runs 2 pods of 50m each under an HPA with a maximum of 5. The quota has room for production at its maximum, or for a 2-pod Green plus only 3 production pods.

### 6. Release v2: CapacityOps holds it back

```bash
kubectl -n shop set env deploy/podinfo PODINFO_UI_MESSAGE=v2
kubectl -n shop get releaserequests
kubectl -n shop describe releaserequest     # reason, per-quota numbers, events
```

Expected: one `ReleaseRequest` in phase `Queued`, decision `Insufficient`, reason code `InsufficientQuota`. In CI the reason read:

```text
InsufficientQuota: requests.cpu in ResourceQuota/hpa-b/compute: needs 350m, but only 0 is left after 100m used, 0 reserved and 150m protected headroom
```

(Your namespace name differs.) The release needs 350m: Green and the promotion that replaces the protected production pods. 150m is protected for production's next HPA scale-up. Green stays at 0 replicas, and Flagger keeps the Canary `Waiting` and asks again every 10 seconds.

### 7. Optional: load production and watch it scale

```bash
kubectl create namespace loadgen
kubectl -n loadgen run load --image=fortio/fortio:1.77.0@sha256:516a4d9369652532ce85c1a7bb7893478fb8deb8f984df01d0a7cd7bcc3afeec \
  --restart=Never -- load -qps 2500 -c 32 -t 120s http://podinfo.shop:9898/
kubectl -n shop get hpa podinfo-primary -w
kubectl -n shop get events --field-selector reason=FailedCreate
```

Expected: the HPA scales production towards 5 replicas and there are no `FailedCreate` events, because Green did not take the quota. (In case A of the benchmark, with no gate, Green took it and production stayed at 3 of 5.) On one Kind node, how far the HPA scales depends on the CPU the load generator gets.

### 8. Restore capacity: the release continues by itself

```bash
kubectl -n shop patch resourcequota compute --type=merge -p '{"spec":{"hard":{"requests.cpu":"800m"}}}'
kubectl -n shop get releaserequests -w
```

Expected sequence: `Queued` → `Approved` → `Deploying` → `Completed`. Do this within the policy's `queueTimeout` (15 minutes in the example); after that the request ends `Failed` (`QueueTimeout`) and the next change to the target opens a new one. Flagger scales Green, runs the analysis, promotes v2, and CapacityOps removes the reservation (`kubectl get capacitypolicies` shows `RESERVATIONS` back at 0).

### 9. Storage conflict (optional)

The storage preflight holds a release whose pods would share a writable volume with running pods. The CI scenarios K07 (enforce) and K08 (audit) in [`tests/kind/run.sh`](../tests/kind/run.sh) build this case with a `ReadWriteOnce` claim. The decision appears in the `STORAGE` column of `kubectl get releaserequests -o wide`.

### Cleanup

```bash
./lab/kind/down.sh       # deletes the Kind cluster and lab/kind/out/
```

To remove only CapacityOps from a cluster you keep, delete the `CapacityPolicy` objects **first**: their ledger finalizer is removed by the running operator ([KNOWN_ISSUES KI-15](../KNOWN_ISSUES.md#ki-15-operational-limits-of-the-ledger-and-queue)). Then delete what was installed in step 3:

```bash
kubectl delete capacitypolicies --all
bin/kustomize build config/default | kubectl delete -f -
```

Remove the gate webhooks from any Canary first, or Flagger will wait at `confirm-rollout` for an operator that no longer exists.

## Troubleshooting

See [troubleshooting.md](troubleshooting.md).
