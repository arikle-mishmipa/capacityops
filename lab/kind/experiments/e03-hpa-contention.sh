#!/usr/bin/env bash
# E3: does Green consume quota the production HPA needs?
#   a: control, no rollout        b: Green leaves room for 1 more pod
#   c: Green leaves no room
# Metrics Server is installed for this experiment only and removed afterwards.
source "$(dirname "$0")/../lib.sh"
guard

cleanup_metrics() { h uninstall metrics-server -n kube-system >/dev/null 2>&1 || true; }
trap 'observe_stop; cleanup_metrics' EXIT
h upgrade --install metrics-server metrics-server \
  --repo https://kubernetes-sigs.github.io/metrics-server/ --version "$METRICS_SERVER_CHART_VERSION" \
  --namespace kube-system --set image.tag="$METRICS_SERVER_IMAGE_TAG" \
  --set 'args={--kubelet-insecure-tls}' --wait --timeout 5m >/dev/null

wait_hpa_metrics() {
  local end=$((SECONDS + 180))
  while [ "$SECONDS" -lt "$end" ]; do
    [ -n "$(k -n "$NS" get hpa podinfo-primary -o jsonpath='{.status.currentMetrics[0].resource.current.averageUtilization}' 2>/dev/null)" ] && return 0
    sleep 5
  done
  die "HPA never reported metrics"
}

# Busy-loop inside each production pod: deterministic CPU load, no load generator pod.
burn_production() {
  local pod
  for pod in $(k -n "$NS" get pods -l app=podinfo-primary -o name); do
    k -n "$NS" exec "$pod" -- sh -c 'timeout 600 sh -c "while :; do :; done" >/dev/null 2>&1 &'
  done
  log "CPU load started on production pods"
}

# run_case <id> <quota> <with-rollout 0|1>
run_case() {
  HPA=1 HPA_MIN=2 HPA_MAX=4 REPLICAS=2 ITERATIONS=60 CANARY_PD=60 setup_app
  set_quota "$2"
  wait_hpa_metrics
  observe_start "$1"
  if [ "$3" = 1 ]; then
    new_revision rev-b
    wait_phase "Progressing" 60
    k -n "$NS" rollout status deploy/podinfo --timeout=90s >/dev/null
    log "green replicas: $(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}')"
  fi
  burn_production
  hold 180
  log "production: desired=$(k -n "$NS" get deploy podinfo-primary -o jsonpath='{.spec.replicas}') ready=$(k -n "$NS" get deploy podinfo-primary -o jsonpath='{.status.readyReplicas}')"
  log "canary: phase=$(canary_phase) iterations=$(k -n "$NS" get canary podinfo -o jsonpath='{.status.iterations}')"
  observe_stop
}

run_case e03a-hpa-control 500m 0
run_case e03b-hpa-one-slot 500m 1
run_case e03c-hpa-no-slot 400m 1
