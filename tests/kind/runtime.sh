#!/usr/bin/env bash
# E28/E29: the scanned image starts and works on a real node of the given
# architecture. GitHub Actions only (lib.sh kind_guard).
# Usage: runtime.sh <amd64|arm64>
source "$(dirname "$0")/lib.sh"
kind_guard
mkdir -p "$EVIDENCE"
RESULTS="$EVIDENCE/results.tsv"
ARCH="${1:?usage: runtime.sh amd64|arm64}"
ID="E28"; [ "$ARCH" = arm64 ] && ID="E29"

install_capacityops
node="$(kind get nodes --name "$CLUSTER" | head -1)"
want="$(python3 -I "$REPO_DIR/tests/ci/oci_digests.py" "$RUNNER_TEMP/image/capacityops.oci.tar" "$ARCH")"
docker exec "$node" crictl images --no-trunc >"$EVIDENCE/node-images.txt"
k get nodes -o wide >"$EVIDENCE/nodes.txt"
k -n "$OPERATOR_NS" get pods -o yaml >"$EVIDENCE/operator-pods.yaml"

check "$ID.1" "node architecture is $ARCH" test "$(k get node -o jsonpath='{.items[0].status.nodeInfo.architecture}')" = "$ARCH"
check "$ID.2" "the node runs the scanned image (config digest $want)" grep -q "${want#sha256:}" "$EVIDENCE/node-images.txt"
check "$ID.3" "both replicas Ready (liveness and readiness probes pass; runAsNonRoot enforced by the kubelet)" \
  ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 2
wait_for 60 bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get lease 19f7346e.capacityops.io -o jsonpath='{.spec.holderIdentity}' | grep -q ."
check "$ID.4" "one replica holds the leader lease" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get lease 19f7346e.capacityops.io -o jsonpath='{.spec.holderIdentity}' | grep -q ."

# The controllers work: a direct ReleaseRequest that fits is approved.
k apply -f - <<EOF
apiVersion: capacity.capacityops.io/v1alpha1
kind: CapacityPolicy
metadata: {name: runtime}
spec:
  namespaceSelector: {matchLabels: {e2e.capacityops.io/mode: runtime}}
  mode: enforce
EOF
k create namespace rt
k label namespace rt e2e.capacityops.io/mode=runtime
k apply -f - <<EOF
apiVersion: v1
kind: ResourceQuota
metadata: {name: rt, namespace: rt}
spec:
  hard: {requests.cpu: "1", requests.memory: 1Gi, pods: "10"}
EOF
app rt web v1 50m
k -n rt rollout status deploy/web --timeout=120s
k apply -f - <<EOF
apiVersion: capacity.capacityops.io/v1alpha1
kind: ReleaseRequest
metadata: {name: web-v1, namespace: rt}
spec:
  target: {name: web}
  revision: v1
  strategy: BlueGreen
EOF
wait_for 90 bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n rt get releaserequest web-v1 -o jsonpath='{.status.phase}')\" = Approved ]"
k -n rt get releaserequest web-v1 -o yaml >"$EVIDENCE/releaserequest.yaml"
check "$ID.5" "a direct ReleaseRequest that fits is Approved on $ARCH" \
  bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n rt get releaserequest web-v1 -o jsonpath='{.status.phase}')\" = Approved ]"
check "$ID.6" "the ledger holds its reservation" reservations_are runtime 1
check "$ID.7" "the revision lock is in force for the reserved target" \
  bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n rt set env deploy/web E2E_PROBE=1 2>&1 | grep -q 'CapacityOps revision lock'"
operator_logs >"$EVIDENCE/capacityops.log" 2>&1 || true
check "$ID.8" "no panic in the operator logs" bash -c "! grep -qi panic '$EVIDENCE/capacityops.log'"
echo "failed checks: $FAILED"
[ "$FAILED" -eq 0 ]
