#!/usr/bin/env bash
# Create the single-node lab cluster, Flagger (kubernetes provider, no Prometheus)
# and the webhook recorder. Safe to re-run.
source "$(dirname "$0")/lib.sh"
mkdir -p "$OUT_ROOT"

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
  kind create cluster --name "$CLUSTER_NAME" --image "$KIND_NODE_IMAGE" \
    --config "$LAB_DIR/kind-config.yaml" --kubeconfig "$KUBECONFIG" --wait 180s
elif [ ! -s "$KUBECONFIG" ]; then
  kind export kubeconfig --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG"
fi
chmod 600 "$KUBECONFIG"
guard

h pull flagger --repo https://flagger.app --version "$FLAGGER_VERSION" --destination "$OUT_ROOT"
echo "$FLAGGER_CHART_SHA256  $OUT_ROOT/flagger-$FLAGGER_VERSION.tgz" | shasum -a 256 -c -
h upgrade --install flagger "$OUT_ROOT/flagger-$FLAGGER_VERSION.tgz" \
  --namespace flagger-system --create-namespace \
  --set meshProvider=kubernetes \
  --set prometheus.install=false \
  --set image.tag="$FLAGGER_IMAGE_TAG" \
  --set resources.limits.cpu=200m --set resources.limits.memory=128Mi \
  --wait --timeout 5m

k create namespace "$TOOLS_NS" --dry-run=client -o yaml | k apply -f -
k -n "$TOOLS_NS" create configmap hookrec --from-file="$LAB_DIR/hookrec/hookrec.py" --dry-run=client -o yaml | k apply -f -
sed "s#__PYTHON_IMAGE__#$PYTHON_IMAGE#" "$LAB_DIR/hookrec/hookrec.yaml" | k apply -f -
k -n "$TOOLS_NS" rollout status deploy/hookrec --timeout=180s
echo "Lab ready. Use: KUBECONFIG=$KUBECONFIG kubectl --context $CTX get pods -A"
