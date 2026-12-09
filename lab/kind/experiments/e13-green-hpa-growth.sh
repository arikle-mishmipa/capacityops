#!/usr/bin/env bash
# E13 (extends E8): can the target's HPA grow Green beyond its initial size
# during analysis? Load is applied to the Green pods only.
source "$(dirname "$0")/../lib.sh"
guard
cleanup_metrics() { h uninstall metrics-server -n kube-system >/dev/null 2>&1 || true; }
trap 'observe_stop; cleanup_metrics' EXIT
h upgrade --install metrics-server metrics-server \
  --repo https://kubernetes-sigs.github.io/metrics-server/ --version "$METRICS_SERVER_CHART_VERSION" \
  --namespace kube-system --set image.tag="$METRICS_SERVER_IMAGE_TAG" \
  --set 'args={--kubelet-insecure-tls}' --wait --timeout 5m >/dev/null

HPA=1 HPA_MIN=1 HPA_MAX=4 REPLICAS=1 ITERATIONS=15 setup_app
observe_start e13-green-hpa-growth
new_revision rev-b
wait_phase "Progressing" 60
k -n "$NS" rollout status deploy/podinfo --timeout=90s >/dev/null
log "green replicas after approval: $(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}')"
for pod in $(k -n "$NS" get pods -l app=podinfo -o name); do
  k -n "$NS" exec "$pod" -- sh -c 'timeout 120 sh -c "while :; do :; done" >/dev/null 2>&1 &'
done
log "CPU load started on Green pods only"
hold 90
log "green replicas under load: $(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}'), production: $(k -n "$NS" get deploy podinfo-primary -o jsonpath='{.spec.replicas}')"
wait_phase "Succeeded|Failed" 240
