#!/usr/bin/env bash
# Phase D Kind scenarios: CapacityOps as Flagger's confirm-rollout,
# confirm-promotion and rollback gate on a real cluster (Experiments B and C).
#
# GitHub Actions only (see lib.sh kind_guard). The workflow creates the cluster,
# loads the image and calls: run.sh setup && run.sh scenarios
# Results: $EVIDENCE/results.tsv (one PASS/FAIL line per check) plus snapshots.
source "$(dirname "$0")/lib.sh"
kind_guard
mkdir -p "$EVIDENCE"
RESULTS="$EVIDENCE/results.tsv"

setup() {
  log "install Flagger $FLAGGER_VERSION (kubernetes provider, no Prometheus)"
  mkdir -p "$OUT_ROOT/helm"
  h pull flagger --repo https://flagger.app --version "$FLAGGER_VERSION" --destination "$OUT_ROOT/helm"
  echo "$FLAGGER_CHART_SHA256  $OUT_ROOT/helm/flagger-$FLAGGER_VERSION.tgz" | sha256sum -c -
  h upgrade --install flagger "$OUT_ROOT/helm/flagger-$FLAGGER_VERSION.tgz" \
    --namespace flagger-system --create-namespace \
    --set meshProvider=kubernetes --set prometheus.install=false \
    --set image.tag="$FLAGGER_IMAGE_TAG" --wait --timeout 5m

  log "deploy CapacityOps $IMG"
  "$REPO_DIR/bin/kustomize" build "$REPO_DIR/config/default" |
    sed "s#image: controller:latest#image: $IMG#" | k apply --server-side -f -
  k -n "$OPERATOR_NS" rollout status deploy/capacityops-controller-manager --timeout=180s

  # Two policies, so one namespace set is enforced and the other audited.
  for mode in enforce audit; do
    k apply -f - <<EOF
apiVersion: capacity.capacityops.io/v1alpha1
kind: CapacityPolicy
metadata: {name: e2e-$mode}
spec:
  namespaceSelector: {matchLabels: {e2e.capacityops.io/mode: $mode}}
  mode: $mode
  hpaProtection: {mode: NextScaleUp}
  promotion: {reserve: true}
  maxConcurrentRollouts: 1
  queueTimeout: 15m
  approvalTTL: 10m
EOF
  done
  for ns in e2e:enforce e2e-storage:enforce e2e-audit:audit; do
    k create namespace "${ns%%:*}"
    k label namespace "${ns%%:*}" "e2e.capacityops.io/mode=${ns#*:}"
  done
}

# quota <cpu>: the e2e namespace's only ResourceQuota (CPU is the binding dimension).
quota() {
  k apply -f - <<EOF
apiVersion: v1
kind: ResourceQuota
metadata: {name: e2e, namespace: e2e}
spec:
  hard: {requests.cpu: "$1", requests.memory: 4Gi, limits.cpu: "16", limits.memory: 8Gi, pods: "30"}
EOF
  log "quota e2e requests.cpu=$1"
}

ns=e2e app_name=podinfo

k01_baseline() { # T01, AT1, AT12: sufficient quota, full rollout, reservation released.
  quota 2
  app $ns $app_name v1 100m
  k -n $ns rollout status deploy/$app_name --timeout=120s
  canary $ns $app_name 4
  wait_for 180 phase_is $ns $app_name Initialized
  snap $ns k01-initialized
  set_rev $ns $app_name v2
  wait_for 90 rr_phase_is $ns "Approved|Deploying|Completed"
  snap $ns k01-approved
  check K01.1 "T01: gate creates one ReleaseRequest and approves v2" rr_phase_is $ns "Approved|Deploying|Completed"
  wait_for 300 phase_is $ns $app_name Succeeded
  snap $ns k01-succeeded
  check K01.2 "T01/AT12: Flagger promotes v2 (Canary Succeeded)" phase_is $ns $app_name Succeeded
  check K01.3 "T01: primary runs v2" primary_is $ns $app_name v2
  wait_for 120 rr_phase_is $ns Completed
  check K01.4 "AT12: ReleaseRequest Completed (CanarySucceeded)" rr_reason_is $ns CanarySucceeded
  wait_for 120 reservations_are e2e-enforce 0
  check K01.5 "AT12/E10: reservation released after completion" reservations_are e2e-enforce 0
  check K01.6 "AT10: one ReleaseRequest for one revision despite repeated gate calls" test "$(rr_count $ns)" = 1
  snap $ns k01-done
}

k02_blocked() { # Experiment B: T02, T04, AT2, AT18: Green does not fit; nothing is created.
  # Usage is 200m (two primary pods); Green needs 2 x 100m more, so 300m cannot hold it.
  quota 300m
  set_rev $ns $app_name v3
  wait_for 90 rr_phase_is $ns Queued
  sleep 30 # several Flagger intervals: the gate must keep holding
  snap $ns k02-held
  check K02.1 "T02/AT2: v3 queued in enforce mode" rr_phase_is $ns Queued
  check K02.2 "AT2: decision reason visible (InsufficientQuota)" rr_reason_is $ns InsufficientQuota
  check K02.3 "T04/Exp B: Green stays at 0 replicas" replicas_are $ns $app_name 0
  check K02.4 "T04/Exp B: no Green pod exists" green_pods_are $ns $app_name 0
  check K02.5 "Exp B: no quota-rejected pod creation" no_events $ns "FailedCreate"
  check K02.6 "Exp B: Flagger reports it is waiting for approval" events_have $ns "waiting for approval"
  check K02.7 "Exp B: primary still serves v2" primary_is $ns $app_name v2
}

k03_restored() { # Experiment C: AT11: quota raised, request re-evaluated, Flagger continues.
  quota 2
  wait_for 90 rr_phase_is $ns "Approved|Deploying|Completed"
  snap $ns k03-approved
  check K03.1 "AT11/Exp C: queued v3 approved after the quota increase" rr_phase_is $ns "Approved|Deploying|Completed"
  wait_for 300 phase_is $ns $app_name Succeeded
  check K03.2 "Exp C: Flagger promotes v3" primary_is $ns $app_name v3
  wait_for 120 reservations_are e2e-enforce 0
  check K03.3 "Exp C/E10: reservation released after promotion" reservations_are e2e-enforce 0
  snap $ns k03-done
}

k04_promotion_hold() { # T14, E14b: promotion no longer fits; held, then resumed.
  set_rev $ns $app_name v4
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 ready_is $ns $app_name 2
  # Green is running (usage 400m); the primary's rolling update needs one more pod.
  quota 400m
  wait_for 180 phase_is $ns $app_name WaitingPromotion
  sleep 25
  snap $ns k04-held
  check K04.1 "T14/E14b: promotion held while the primary surge does not fit" phase_is $ns $app_name "WaitingPromotion|Progressing"
  check K04.2 "T14: primary not updated while held" primary_is $ns $app_name v3
  check K04.3 "E14b: the reservation is kept while held" reservations_are e2e-enforce 1
  quota 2
  wait_for 240 phase_is $ns $app_name Succeeded
  check K04.4 "T14: promotion proceeds after the quota is restored" primary_is $ns $app_name v4
  snap $ns k04-done
}

k05_failed() { # T11, AT13: analysis fails, Flagger rolls back, reservation released.
  canary $ns $app_name 4 "      - {name: check, type: rollout, url: http://127.0.0.1:1/unreachable, timeout: 2s}"
  set_rev $ns $app_name v5
  wait_for 240 phase_is $ns $app_name Failed
  snap $ns k05-failed
  check K05.1 "T11/AT13: Flagger rolls back the failing v5" phase_is $ns $app_name Failed
  check K05.2 "AT13: primary still serves v4" primary_is $ns $app_name v4
  wait_for 120 rr_phase_is $ns Failed
  check K05.3 "AT13: ReleaseRequest Failed (CanaryFailed)" rr_reason_is $ns CanaryFailed
  wait_for 120 reservations_are e2e-enforce 0
  check K05.4 "AT13/E10: reservation released once Green is gone" reservations_are e2e-enforce 0
  check K05.5 "AT13: Green scaled to 0" replicas_are $ns $app_name 0
  check K05.6 "AT12: v2, v3 and v4 all report Completed, although v5 followed v4 within seconds" rr_phase_count_is $ns Completed 3
  canary $ns $app_name 4
  snap $ns k05-done
}

k06_midflight_no_fit() { # T13, AT16, D11, R5: a revision that does not fit arrives mid-analysis.
  set_rev $ns $app_name v6
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 phase_is $ns $app_name Progressing
  # v7 asks for 1 CPU per pod: 2 Green pods (2000m) plus the primary (200m) exceed 2 CPU.
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v7"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"1"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"1"}]'
  log "release $ns/$app_name -> v7 (1 CPU per pod) during the v6 analysis"
  # Measured, not assumed: Flagger halts at its canary readiness check while the
  # target cannot finish rolling out, so it never reaches the rollback hook; it
  # fails the rollout only when the Deployment's progress deadline (60 s) expires.
  wait_for 240 phase_is $ns $app_name Failed
  snap $ns k06a-failed
  check K06a.1 "T13: Flagger fails the stuck v7 after the Deployment progress deadline" phase_is $ns $app_name Failed
  check K06a.2 "D11: primary untouched (still v4)" primary_is $ns $app_name v4
  check K06a.3 "T13: the target's own partial rollout hit quota (FailedCreate); the gate is not asked" events_have $ns "FailedCreate"
  check K06a.4 "T13: the v6 request is superseded by the mid-rollout revision" rr_exists_with_phase $ns Superseded
  wait_for 120 replicas_are $ns $app_name 0
  check K06a.5 "T13: Green scaled to 0 after the failure" replicas_are $ns $app_name 0
  wait_for 120 reservations_are e2e-enforce 0
  check K06a.6 "E10: the v6 reservation is held while its pods run, then released" reservations_are e2e-enforce 0
  k -n "$OPERATOR_NS" logs deploy/capacityops-controller-manager --tail=-1 2>/dev/null |
    grep '"hook": "rollback", "namespace": "e2e"' >"$EVIDENCE/e2e/k06a-rollback-calls.txt" || true
  log "rollback hook calls for e2e so far: $(wc -l <"$EVIDENCE/e2e/k06a-rollback-calls.txt")"
}

k06_midflight_unsafe() { # AT16, D11: a mid-rollout revision fits CPU but is refused (storage); the rollback hook aborts it.
  k apply -f - <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: scratch, namespace: $ns}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 16Mi}}}
---
apiVersion: v1
kind: Pod
metadata: {name: writer, namespace: $ns}
spec:
  terminationGracePeriodSeconds: 1
  containers:
    - name: writer
      image: $PODINFO_IMAGE
      resources: {requests: {cpu: 50m, memory: 16Mi}, limits: {cpu: 50m, memory: 32Mi}}
      volumeMounts: [{name: scratch, mountPath: /scratch}]
  volumes: [{name: scratch, persistentVolumeClaim: {claimName: scratch}}]
YAML
  k -n $ns wait pod/writer --for=condition=Ready --timeout=120s
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v8"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"100m"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"100m"}]'
  log "release $ns/$app_name -> v8"
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 phase_is $ns $app_name Progressing
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v9"},
    {"op":"add","path":"/spec/template/spec/volumes","value":[{"name":"scratch","persistentVolumeClaim":{"claimName":"scratch"}}]},
    {"op":"add","path":"/spec/template/spec/containers/0/volumeMounts","value":[{"name":"scratch","mountPath":"/scratch"}]}]'
  log "release $ns/$app_name -> v9 (writes the claim the unmanaged writer uses) during the v8 analysis"
  wait_for 180 phase_is $ns $app_name Failed
  snap $ns k06b-aborted
  check K06b.1 "AT16: Flagger aborts v9 because the rollback hook answered 200" events_have $ns "Rolling back .*manual webhook invoked"
  check K06b.2 "D11: primary untouched (still v4)" primary_is $ns $app_name v4
  check K06b.3 "AT16: the v9 request records the storage refusal" rr_reason_is $ns "SharedWritableVolume"
  wait_for 120 replicas_are $ns $app_name 0
  check K06b.4 "AT16: Green scaled to 0 after the abort" replicas_are $ns $app_name 0
  wait_for 120 reservations_are e2e-enforce 0
  check K06b.5 "AT16: no reservation left behind" reservations_are e2e-enforce 0
  k -n $ns delete pod writer --wait=false
}

storage_app() { # storage_app <ns>: RWO claim on Kind's local-path provisioner, written by every pod.
  k apply -f - <<EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: $1}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 64Mi}}}
EOF
  app "$1" db s1 50m data
  k -n "$1" rollout status deploy/db --timeout=180s
  canary "$1" db 2
  wait_for 180 phase_is "$1" db Initialized
}

k07_storage_enforce() { # S02, S13: CPU fits, storage blocks the Blue/Green release.
  storage_app e2e-storage
  set_rev e2e-storage db s2
  wait_for 90 rr_phase_is e2e-storage Queued
  sleep 20
  snap e2e-storage k07-held
  check K07.1 "S02/S13: release queued for shared writable RWO storage" rr_reason_is e2e-storage "SharedWritableVolume|ExclusiveVolumeConflict"
  check K07.2 "S13: decision Unsafe (capacity fits)" rr_decision_is e2e-storage Unsafe
  check K07.3 "S02: no Green pod mounts the claim" green_pods_are e2e-storage db 0
  check K07.4 "S02: storage evidence names the claim" test -n "$(rr_field e2e-storage '{.status.storage.volumes[0].identity}')"
}

k08_storage_audit() { # S12: audit mode reports the conflict and does not interfere.
  storage_app e2e-audit
  set_rev e2e-audit db s2
  wait_for 240 phase_is e2e-audit db Succeeded
  snap e2e-audit k08-done
  check K08.1 "S12: audit mode lets Flagger promote" primary_is e2e-audit db s2
  check K08.2 "S12: the storage risk is reported as an Event" events_have e2e-audit "StorageRisk"
  check K08.3 "S12: audit request records the storage conflict" rr_storage_is e2e-audit Conflict
}

scenarios() {
  local t0=$SECONDS
  k01_baseline; k02_blocked; k03_restored; k04_promotion_hold; k05_failed; k06_midflight_no_fit; k06_midflight_unsafe
  k07_storage_enforce; k08_storage_audit
  log "scenarios took $((SECONDS - t0)) s"
}

collect() {
  k -n "$OPERATOR_NS" logs deploy/capacityops-controller-manager --tail=-1 >"$EVIDENCE/capacityops.log" 2>&1 || true
  k -n flagger-system logs deploy/flagger --tail=-1 >"$EVIDENCE/flagger.log" 2>&1 || true
  k get releaserequests -A -o wide >"$EVIDENCE/releaserequests.txt" 2>&1 || true
  k get nodes -o wide >"$EVIDENCE/nodes.txt" 2>&1 || true
  { kubectl version --client; helm version; kind version; } >"$EVIDENCE/versions.txt" 2>&1 || true
}

case "${1:-}" in
  setup) setup ;;
  scenarios) scenarios; collect; echo "failed checks: $FAILED"; [ "$FAILED" -eq 0 ] ;;
  collect) collect ;;
  *) die "usage: run.sh setup|scenarios|collect" ;;
esac
