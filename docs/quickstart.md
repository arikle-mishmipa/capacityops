# Quick start: build, install and see a release held back

This guide installs **CapacityOps v1.0.0-alpha.1** from source on a disposable Kind cluster. It then walks through the production-protection scenario from [benchmarks.md](benchmarks.md): a Blue/Green release that would starve production's HPA is queued, production scales freely, and the release continues automatically once capacity exists.

> **For isolated technical evaluation only. Do not install this release in production, or in a shared or untrusted cluster.**
>
> - The gate is **not authenticated**, and no gate **NetworkPolicy** is included.
> - There is **no mid-rollout revision locking**.
> - Reservations are **logical**: they are not enforced Kubernetes quota reservations, and **unmanaged workloads can consume reserved capacity**.
> - Persistent storage validation does **not** guarantee application-level data integrity.
>
> Details: [KNOWN_ISSUES.md](../KNOWN_ISSUES.md).

**How these instructions are checked.** The [release validation workflow](../.github/workflows/release-validation.yml) extracts every `bash` block under "Option B" from this file and runs them, in order, on a GitHub-hosted runner, adding only its own assertions between steps. The one substitution: it checks out the commit under test instead of the tag in step 1.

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

Use a machine or VM where creating a throwaway Kind cluster is acceptable. The lab scripts use their own kubeconfig (`lab/kind/out/kubeconfig`) and never touch your default one. Run all steps in one shell, in order. Some steps wait in an `until` loop; press Ctrl-C if one does not finish within a few minutes and see [troubleshooting.md](troubleshooting.md).

Check the tools:

```bash
docker version --format 'docker {{.Server.Version}}'
kind version
kubectl version --client
helm version --short
make --version | head -1
go version
python3 --version
git --version
```

### 1. Get the source

```bash
git clone https://github.com/arikle-mishmipa/capacityops.git
cd capacityops
git checkout v1.0.0-alpha.1
```

Before the tag is published, use `git checkout release/v1.0.0-alpha.1` instead.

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
kubectl -n shop wait canary/podinfo --for=jsonpath='{.status.phase}'=Initialized --timeout=5m
kubectl -n shop wait hpa/podinfo-primary --for=condition=ScalingActive --timeout=5m
kubectl -n shop get deploy,hpa,canary
```

The namespace `shop` has a CPU quota of 250m. Production (`podinfo-primary`, created by Flagger) runs 2 pods of 50m each under an HPA with a maximum of 5. The quota has room for production at its maximum, or for a 2-pod Green plus only 3 production pods. The last command shows the Canary `Initialized`.

### 6. Release v2: CapacityOps holds it back

```bash
kubectl -n shop set env deploy/podinfo PODINFO_UI_MESSAGE=v2
until kubectl -n shop get releaserequests -o jsonpath='{.items[*].status.phase}' | grep -q Queued; do sleep 5; done
kubectl -n shop get releaserequests
kubectl -n shop describe releaserequest     # reason, per-quota numbers, events
kubectl -n shop get deploy podinfo          # Green: 0 replicas
```

Expected: one `ReleaseRequest` in phase `Queued`, decision `Insufficient`, reason code `InsufficientQuota`. In CI the reason read:

```text
InsufficientQuota: requests.cpu in ResourceQuota/hpa-b/compute: needs 350m, but only 0 is left after 100m used, 0 reserved and 150m protected headroom
```

(Your namespace name differs.) The release needs 350m: Green and the promotion that replaces the protected production pods. 150m is protected for production's next HPA scale-up. Green stays at 0 replicas, and Flagger keeps the Canary `Waiting` and asks again every 10 seconds.

### 7. Load production and watch it scale while the release waits

```bash
kubectl create namespace loadgen
kubectl -n loadgen run load --image=fortio/fortio:1.77.0@sha256:516a4d9369652532ce85c1a7bb7893478fb8deb8f984df01d0a7cd7bcc3afeec \
  --restart=Never -- load -qps 2500 -c 32 -t 150s http://podinfo.shop:9898/
until [ "$(kubectl -n shop get deploy podinfo-primary -o jsonpath='{.status.availableReplicas}')" -ge 4 ]; do sleep 5; done
kubectl -n shop get hpa podinfo-primary
kubectl -n shop get events --field-selector reason=FailedCreate
```

Expected: production reaches at least 4 available replicas and there are no `FailedCreate` events, because Green did not take the quota. Had Green started (100m), the quota would have stopped production at 3 pods, as in case A of the [benchmark](benchmarks.md). On one Kind node, how far the HPA scales depends on the CPU the load generator gets.

### 8. Restore capacity: the release continues by itself

```bash
kubectl -n shop patch resourcequota compute --type=merge -p '{"spec":{"hard":{"requests.cpu":"800m"}}}'
kubectl -n shop wait canary/podinfo --for=jsonpath='{.status.phase}'=Succeeded --timeout=10m
kubectl -n shop wait releaserequests --all --for=jsonpath='{.status.phase}'=Completed --timeout=3m
kubectl -n shop get releaserequests
kubectl get capacitypolicies
```

The request goes `Queued` → `Approved` → `Deploying` → `Completed`: Flagger scales Green, runs the analysis and promotes v2, and CapacityOps removes the reservation (the `RESERVATIONS` column of the last command is empty when there are none). Do this within the policy's `queueTimeout` (15 minutes in the example); after that the request ends `Failed` (`QueueTimeout`) and the next change to the target opens a new one.

### 9. A direct ReleaseRequest, without Flagger

A direct request names the workload that holds the new pod template (`web-green`, at 0 replicas) and the production workload (`web`). Ask first, then start Green:

```bash
kubectl apply -f examples/quickstart/03-direct-request.yaml
kubectl -n shop-direct wait releaserequest/web-manual --for=jsonpath='{.status.phase}'=Approved --timeout=2m
kubectl -n shop-direct describe releaserequest web-manual
kubectl -n shop-direct scale deploy/web-green --replicas=1      # approved: start Green
kubectl -n shop-direct wait releaserequest/web-manual --for=jsonpath='{.status.phase}'=Deploying --timeout=2m
kubectl -n shop-direct scale deploy/web-green --replicas=0      # done: remove Green
kubectl -n shop-direct wait releaserequest/web-manual --for=jsonpath='{.status.phase}'=Completed --timeout=3m
```

The request goes `Approved` → `Deploying` → `Completed`. Then remove it:

```bash
kubectl -n shop-direct delete releaserequest web-manual
```

A direct request is evaluated and reserved like a gated one, but it is **advisory**: nothing stops a Deployment that does not wait for the answer ([KNOWN_ISSUES KI-13](../KNOWN_ISSUES.md#ki-13-direct-releaserequests-are-advisory)). It cannot tell promotion from rollback; only the Flagger integration can. A request made for a workload that already runs the new template is reported as `Deploying` at once.

### Storage conflict (optional, not scripted here)

The storage preflight holds a release whose pods would share a writable volume with running pods. The CI scenarios K07 (enforce) and K08 (audit) in [`tests/kind/run.sh`](../tests/kind/run.sh) build this case with a `ReadWriteOnce` claim. The decision appears in the `STORAGE` column of `kubectl get releaserequests -o wide`.

### Cleanup

To remove only CapacityOps from a cluster you keep: first take the gate webhooks out of every Canary (otherwise Flagger waits at `confirm-rollout` for an operator that no longer exists), then delete the `CapacityPolicy` objects (their ledger finalizer is removed by the running operator), then the installed manifests:

```bash
kubectl -n shop patch canary podinfo --type=json -p '[{"op":"remove","path":"/spec/analysis/webhooks"}]'
kubectl delete capacitypolicies --all --timeout=3m
bin/kustomize build config/default | kubectl delete -f - --timeout=3m
```

To delete the whole lab (the Kind cluster and `lab/kind/out/`):

```bash
./lab/kind/down.sh
```

## Troubleshooting

See [troubleshooting.md](troubleshooting.md).
