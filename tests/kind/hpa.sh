#!/usr/bin/env bash
# Production HPA under a Blue/Green release: Flagger alone (case A) versus
# Flagger with the CapacityOps gate (case B). GitHub Actions only (kind_guard).
#
# Same app, quota and load in both cases. Production (podinfo-primary) is
# autoscaled by a real HPA on CPU from metrics-server; the load is HTTP from
# fortio against the production Service, so latency and errors are measured
# from the client side. Requires: run.sh setup (Flagger, CapacityOps, policies).
source "$(dirname "$0")/lib.sh"
kind_guard
mkdir -p "$EVIDENCE/hpa"
RESULTS="$EVIDENCE/results-hpa.tsv"

FORTIO_IMAGE="fortio/fortio:1.77.0@sha256:516a4d9369652532ce85c1a7bb7893478fb8deb8f984df01d0a7cd7bcc3afeec"
QPS="${HPA_QPS:-2500}"
SEGMENTS="${HPA_SEGMENTS:-4}"   # load segments of 30 s each
QUOTA_CPU=250m                  # production at its HPA maximum (5 x 50m), or Green (2 x 50m) + only 3 production pods
# Case B after the load: 100m used + 150m NextScaleUp headroom (2 -> 5 pods) + 350m release demand
# (Green 2 pods, and a promotion that replaces the 5 protected production pods) = 600m.
RAISED_CPU=800m

install_metrics() {
  log "install metrics-server $METRICS_SERVER_CHART_VERSION"
  h upgrade --install metrics-server metrics-server \
    --repo https://kubernetes-sigs.github.io/metrics-server/ --version "$METRICS_SERVER_CHART_VERSION" \
    --namespace kube-system --set image.tag="$METRICS_SERVER_IMAGE_TAG" \
    --set 'args={--kubelet-insecure-tls}' --wait --timeout 5m >/dev/null
  k create namespace loadgen
}

# hpa_app <ns> <gate: 0|1>
hpa_app() {
  local ns="$1" gate="$2" hooks=""
  k create namespace "$ns"
  if [ "$gate" = 1 ]; then
    k label namespace "$ns" e2e.capacityops.io/mode=enforce
    hooks="    webhooks:
      - {name: capacity-gate, type: confirm-rollout, url: $GATE/confirm-rollout}
      - {name: capacity-promotion, type: confirm-promotion, url: $GATE/confirm-promotion}
      - {name: capacity-abort, type: rollback, url: $GATE/rollback}"
  fi
  k apply -f - <<EOF
apiVersion: v1
kind: ResourceQuota
metadata: {name: compute, namespace: $ns}
spec:
  hard: {requests.cpu: "$QUOTA_CPU", requests.memory: 4Gi, limits.cpu: "16", limits.memory: 8Gi, pods: "30"}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: podinfo, namespace: $ns}
spec:
  progressDeadlineSeconds: 60
  selector: {matchLabels: {app: podinfo}}
  template:
    metadata: {labels: {app: podinfo}}
    spec:
      terminationGracePeriodSeconds: 5
      containers:
        - name: podinfo
          image: $PODINFO_IMAGE
          env: [{name: PODINFO_UI_MESSAGE, value: "v1"}]
          ports: [{name: http, containerPort: 9898}]
          readinessProbe: {httpGet: {path: /readyz, port: http}, periodSeconds: 2}
          resources:
            requests: {cpu: 50m, memory: 32Mi}
            limits: {cpu: 100m, memory: 64Mi}
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata: {name: podinfo, namespace: $ns}
spec:
  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: podinfo}
  minReplicas: 2
  maxReplicas: 5
  metrics:
    - type: Resource
      resource: {name: cpu, target: {type: Utilization, averageUtilization: 50}}
  behavior:
    scaleDown: {stabilizationWindowSeconds: 30}
---
apiVersion: flagger.app/v1beta1
kind: Canary
metadata: {name: podinfo, namespace: $ns}
spec:
  provider: kubernetes
  targetRef: {apiVersion: apps/v1, kind: Deployment, name: podinfo}
  autoscalerRef: {apiVersion: autoscaling/v2, kind: HorizontalPodAutoscaler, name: podinfo}
  progressDeadlineSeconds: 120
  service: {port: 9898}
  analysis:
    interval: 10s
    threshold: 2
    iterations: 14
$hooks
EOF
  wait_for 240 phase_is "$ns" podinfo Initialized
  wait_for 180 hpa_has_metrics "$ns"
  log "$ns ready: canary $(k -n "$ns" get canary podinfo -o jsonpath='{.status.phase}'), HPA utilization $(hpa_util "$ns")%"
}

hpa_util() { k -n "$1" get hpa podinfo-primary -o jsonpath='{.status.currentMetrics[0].resource.current.averageUtilization}' 2>/dev/null; }
hpa_has_metrics() { [ -n "$(hpa_util "$1")" ]; }
primary_ready_is() { [ "$(k -n "$1" get deploy podinfo-primary -o jsonpath='{.status.readyReplicas}')" = "$2" ]; }
hpa_desired_is() { [ "$(k -n "$1" get hpa podinfo-primary -o jsonpath='{.status.desiredReplicas}')" = "$2" ]; }

# sampler <ns>: one CSV line every 5 s until $EVIDENCE/hpa/<ns>.stop exists.
sampler() {
  set +e
  local ns="$1" f="$EVIDENCE/hpa/$1-samples.csv"
  echo "time,hpa_desired,hpa_current,cpu_util,prod_spec,prod_available,green_spec,green_available,quota_cpu_used,quota_pods_used,failed_create_events,canary_phase,request_phase,ledger_entries" >"$f"
  while [ ! -e "$EVIDENCE/hpa/$ns.stop" ]; do
    local hpa prod green quota fc rr
    hpa="$(k -n "$ns" get hpa podinfo-primary -o jsonpath='{.status.desiredReplicas},{.status.currentReplicas},{.status.currentMetrics[0].resource.current.averageUtilization}' 2>/dev/null || echo ',,')"
    prod="$(k -n "$ns" get deploy podinfo-primary -o jsonpath='{.spec.replicas},{.status.availableReplicas}' 2>/dev/null || echo ',')"
    green="$(k -n "$ns" get deploy podinfo -o jsonpath='{.spec.replicas},{.status.availableReplicas}' 2>/dev/null || echo ',')"
    quota="$(k -n "$ns" get resourcequota compute -o jsonpath="{.status.used['requests\.cpu']},{.status.used.pods}" 2>/dev/null || echo ',')"
    fc="$(k -n "$ns" get events --field-selector reason=FailedCreate -o jsonpath='{range .items[*]}{.count}{"\n"}{end}' 2>/dev/null | awk '{s+=$1} END {print s+0}')"
    rr="$(rr_field "$ns" '{.status.phase}' 2>/dev/null || true)"
    echo "$(now),$hpa,$prod,$green,$quota,$fc,$(k -n "$ns" get canary podinfo -o jsonpath='{.status.phase}' 2>/dev/null),$rr,$(policy_reservations e2e-enforce)" >>"$f"
    sleep 5
  done
}

# load <ns>: $SEGMENTS fortio runs of 30 s each against the production Service.
load() {
  local ns="$1" i
  for i in $(seq 1 "$SEGMENTS"); do
    local pod="fortio-$ns-$i"
    k -n loadgen run "$pod" --image="$FORTIO_IMAGE" --restart=Never --quiet \
      --overrides='{"spec":{"containers":[{"name":"'"$pod"'","image":"'"$FORTIO_IMAGE"'","args":["load","-quiet","-qps","'"$QPS"'","-c","32","-t","30s","-timeout","2s","-json","-","http://podinfo.'"$ns"':9898/"],"resources":{"requests":{"cpu":"500m","memory":"64Mi"}}}]}}' >/dev/null
    wait_for 90 pod_done loadgen "$pod"
    k -n loadgen logs "$pod" >"$EVIDENCE/hpa/$ns-fortio-$i.log" 2>&1 || true
    log "$ns load segment $i done"
  done
}
pod_done() { [[ "$(k -n "$1" get pod "$2" -o jsonpath='{.status.phase}' 2>/dev/null)" =~ ^(Succeeded|Failed)$ ]]; }

start_sampler() { sampler "$1" & SAMPLER_PID=$!; }
stop_sampler() { touch "$EVIDENCE/hpa/$1.stop"; wait "$SAMPLER_PID" 2>/dev/null || true; }

case_a() { # Flagger alone
  local ns=hpa-a t0
  hpa_app $ns 0
  start_sampler $ns
  t0=$SECONDS
  set_rev $ns podinfo v2
  wait_for 120 ready_is $ns podinfo 2
  log "$ns Green ready after $((SECONDS - t0)) s"
  load $ns
  wait_for 300 phase_is $ns podinfo "Succeeded|Failed"
  log "$ns rollout ended ($(k -n $ns get canary podinfo -o jsonpath='{.status.phase}')) after $((SECONDS - t0)) s"
  echo "$((SECONDS - t0))" >"$EVIDENCE/hpa/$ns-rollout-seconds"
  stop_sampler $ns
  snap $ns hpa-a-done
  check HPA-A.1 "baseline is valid: production stayed below its HPA's desired count for at least 20 s" \
    python3 -I "$KIND_DIR/hpa_report.py" --starved "$EVIDENCE/hpa/$ns-samples.csv"
  check HPA-A.2 "baseline is valid: quota refused production (primary) pods while Green held quota" primary_refused $ns
}

primary_refused() { # FailedCreate events of the production ReplicaSets
  k -n "$1" get events --field-selector reason=FailedCreate \
    -o jsonpath='{range .items[*]}{.involvedObject.name}{"\n"}{end}' 2>/dev/null | grep -q '^podinfo-primary-'
}

case_b() { # Flagger with CapacityOps (enforce)
  local ns=hpa-b t0 t1
  hpa_app $ns 1
  start_sampler $ns
  t0=$SECONDS
  set_rev $ns podinfo v2
  wait_for 90 rr_phase_is $ns Queued
  check HPA-B.1 "release queued: Green plus NextScaleUp headroom does not fit" rr_phase_is $ns Queued
  load $ns
  check HPA-B.2 "no Green pod was created while production scaled" green_pods_are $ns podinfo 0
  check HPA-B.3 "production HPA reached the replicas it asked for" \
    python3 -I "$KIND_DIR/hpa_report.py" --reached "$EVIDENCE/hpa/$ns-samples.csv"
  check HPA-B.4 "no FailedCreate event in the namespace" \
    test "$(tail -1 "$EVIDENCE/hpa/$ns-samples.csv" | cut -d, -f11)" = 0
  wait_for 180 hpa_desired_is $ns 2
  wait_for 120 primary_ready_is $ns 2
  k -n $ns patch resourcequota compute --type=merge -p "{\"spec\":{\"hard\":{\"requests.cpu\":\"$RAISED_CPU\"}}}"
  log "quota $ns requests.cpu=$RAISED_CPU"
  t1=$SECONDS
  wait_for 120 rr_phase_is $ns "Approved|Deploying|Completed"
  check HPA-B.5 "the queued release is approved after load and the quota raise" rr_phase_is $ns "Approved|Deploying|Completed"
  wait_for 300 phase_is $ns podinfo Succeeded
  check HPA-B.6 "Flagger promotes v2" phase_is $ns podinfo Succeeded
  wait_for 120 rr_phase_is $ns Completed
  wait_for 120 reservations_are e2e-enforce 0
  check HPA-B.7 "reservation released after the rollout" reservations_are e2e-enforce 0
  log "$ns rollout ended after $((SECONDS - t0)) s ($((SECONDS - t1)) s after the quota raise)"
  echo "$((SECONDS - t0)) $((SECONDS - t1))" >"$EVIDENCE/hpa/$ns-rollout-seconds"
  stop_sampler $ns
  snap $ns hpa-b-done
}

case_c() { # E04: production HPA scales while the target is under the revision lock
  local ns=hpa-c
  hpa_app $ns 1
  # Room for everything: production at its maximum (5 x 50m), Green and the
  # promotion surge. The release is approved at once, so the lock is in force.
  k -n $ns patch resourcequota compute --type=merge -p '{"spec":{"hard":{"requests.cpu":"1"}}}'
  start_sampler $ns
  set_rev $ns podinfo v2
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 phase_is $ns podinfo Progressing
  check HPA-C.1 "E04: the release is approved and reserved before the load" reservations_are e2e-enforce 1
  load $ns &
  local load_pid=$!
  sleep 20
  local out
  if out="$(k -n $ns set env deploy/podinfo E2E_PROBE=during-load 2>&1)"; then log "unexpected: template change admitted"; fi
  echo "$out" >"$EVIDENCE/hpa/$ns-lock.txt"
  check HPA-C.2 "E04: the revision lock is in force during the load" grep -q "CapacityOps revision lock" "$EVIDENCE/hpa/$ns-lock.txt"
  wait "$load_pid"
  check HPA-C.3 "E04: production HPA scaled above its minimum and reached the replicas it asked for, under the lock" \
    python3 -I "$KIND_DIR/hpa_report.py" --reached "$EVIDENCE/hpa/$ns-samples.csv"
  check HPA-C.4 "E04: no FailedCreate event in the namespace" \
    test "$(tail -1 "$EVIDENCE/hpa/$ns-samples.csv" | cut -d, -f11)" = 0
  wait_for 300 phase_is $ns podinfo Succeeded
  check HPA-C.5 "E04: Flagger promotes v2 after the load" phase_is $ns podinfo Succeeded
  wait_for 120 reservations_are e2e-enforce 0
  check HPA-C.6 "E04: reservation released" reservations_are e2e-enforce 0
  stop_sampler $ns
  snap $ns hpa-c-done
}

install_metrics
case_a
case_b
case_c
python3 -I "$KIND_DIR/hpa_report.py" --summary "$EVIDENCE/hpa" >"$EVIDENCE/hpa/summary.md" || true
cat "$EVIDENCE/hpa/summary.md" || true
echo "failed checks: $FAILED"
[ "$FAILED" -eq 0 ]
