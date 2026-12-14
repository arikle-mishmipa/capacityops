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

  log "install CapacityOps $IMG with the Helm chart (admission policies on)"
  install_capacityops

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
  local t_ok=$SECONDS
  snap $ns k01-succeeded
  check K01.2 "T01/AT12: Flagger promotes v2 (Canary Succeeded)" phase_is $ns $app_name Succeeded
  check K01.3 "T01: primary runs v2" primary_is $ns $app_name v2
  wait_for 120 rr_phase_is $ns Completed
  check K01.4 "AT12: ReleaseRequest Completed (CanarySucceeded)" rr_reason_is $ns CanarySucceeded
  wait_for 120 reservations_are e2e-enforce 0
  log "lock and reservation released $((SECONDS - t_ok)) s after the Canary reported Succeeded (2 s polling)"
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
  # The lock lasts until CapacityOps releases the entry, shortly after Flagger
  # reports Succeeded (measured in K01). The next release waits for that.
  wait_for 120 reservations_are e2e-enforce 0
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

# patch_refused <ns> <deploy> <json-patch> <label>: true when the API server
# refuses the patch with the CapacityOps revision lock message.
patch_refused() {
  local out
  if out="$(k -n "$1" patch deploy "$2" --type=json -p "$3" 2>&1)"; then
    log "$4: ADMITTED ($out)"; return 1
  fi
  echo "$out" >>"$EVIDENCE/$1/refusals.txt"
  log "$4: refused: $out"
  grep -q "CapacityOps revision lock" <<<"$out"
}
target_values() { # target_values <ns> <app>: the release markers of the non-primary pods
  k -n "$1" get pods -l "app=$2" -o jsonpath='{range .items[*]}{.metadata.name} {.spec.containers[0].env[0].value}{"\n"}{end}' |
    grep -v -- "-primary-" | cut -d' ' -f2 | sort -u
}
only_value_is() { [ "$(target_values "$1" "$2" | tr '\n' ' ')" = "$3 " ]; }

k06_midflight_no_fit() { # E01, E05, E07, T13, AT16, D37: an incompatible revision during an active release.
  set_rev $ns $app_name v6
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 phase_is $ns $app_name Progressing
  mkdir -p "$EVIDENCE/$ns"
  # Phase D measured that a v7 asking 1 CPU per pod started a partial rollout
  # that held quota until the progress deadline. The revision lock refuses it.
  check E01.1 "E01/E07: kubectl patch to v7 (1 CPU per pod) refused by the revision lock" patch_refused $ns $app_name '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v7"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"1"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"1"}]' "v7 during the v6 analysis"
  check E07.1 "E07: kubectl set env refused" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns set env deploy/$app_name PODINFO_UI_MESSAGE=v7b"
  check E07.2 "E07: kubectl rollout restart refused" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns rollout restart deploy/$app_name"
  check E07.3 "E07: kubectl delete of the target refused" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns delete deploy/$app_name --wait=false"
  check E08.1 "E08: pod-template annotation change refused" patch_refused $ns $app_name \
    '[{"op":"add","path":"/spec/template/metadata/annotations","value":{"capacityops.io/bypass":"yes"}}]' "template annotation"
  check E08.2 "E08: pod-template label change refused" patch_refused $ns $app_name \
    '[{"op":"add","path":"/spec/template/metadata/labels/extra","value":"x"}]' "template label"
  # Deployment metadata does not start pods; it is not guarded.
  check E08.3 "E08: Deployment metadata annotation is allowed (starts no pods)" \
    k -n $ns annotate deploy $app_name e2e.capacityops.io/note=metadata-only --overwrite
  check E08.4 "E08/C25: a manufactured ReleaseRequest status is refused" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns patch releaserequest $(rr_named $ns) --subresource=status --type=merge -p '{\"status\":{\"phase\":\"Approved\"}}'"
  snap $ns e01-refused
  check E01.2 "E01: no FailedCreate (no partial rollout of v7)" no_events $ns "FailedCreate"
  check E01.3 "E01: every Green pod runs the approved v6" only_value_is $ns $app_name v6
  wait_for 300 phase_is $ns $app_name Succeeded
  snap $ns e01-v6-done
  check E05.1 "E05: Flagger promotes v6 while the target is locked" primary_is $ns $app_name v6
  # CapacityOps ends the request once Green's pods are gone, a few seconds after Flagger's Succeeded.
  wait_for 120 rr_phase_is $ns 'Completed|Superseded|Failed|Cancelled|Expired'
  check E01.4 "E01: the v6 request is Completed (not superseded)" rr_phase_is $ns Completed
  wait_for 120 reservations_are e2e-enforce 0
  check E01.5 "E30: the lock and reservation end with the release" reservations_are e2e-enforce 0
  # After the release the same incompatible change is admitted and evaluated
  # normally: it does not fit (2 x 1 CPU + 200m > 2 CPU), so it is queued.
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v7"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"1"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"1"}]'
  log "release $ns/$app_name -> v7 (1 CPU per pod) after v6 ended"
  wait_for 90 rr_phase_is $ns Queued
  sleep 20
  snap $ns e01-v7-queued
  check E03.1 "E03: v7 is admitted after v6 ends and evaluated (Queued: does not fit)" rr_reason_is $ns InsufficientQuota
  check E03.2 "E03: no Green pod for the queued v7" green_pods_are $ns $app_name 0
  check E03.3 "E03: no FailedCreate" no_events $ns "FailedCreate"
  # Restore a fitting v7 (a queued request holds no reservation, so no lock).
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v7"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"100m"},
    {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"100m"}]'
  wait_for 300 phase_is $ns $app_name Succeeded
  check E03.4 "E03: the corrected v7 reconciles and is promoted" primary_is $ns $app_name v7
  wait_for 120 reservations_are e2e-enforce 0
}

k06_race() { # E01 race: template writes race the approval, the lock and Green creation.
  local w="$EVIDENCE/$ns/race-writes.tsv"
  : >"$w"
  set_rev $ns $app_name v8
  # One write every 0.5 s, starting at once: some land before the
  # reservation, the rest must be refused once the lock holds. Flagger asks
  # the gate every 10 s and the gate holds any revision that changes while it
  # is evaluated (Superseded), so when the approval lands is not fixed: keep
  # writing until the lock has refused 10 writes, at least 40 and at most 160
  # writes (about 90 s, nine Flagger checks).
  # Each line records when the write was sent and when kubectl returned: a
  # write is admitted somewhere in between, so only the send time bounds it.
  local sent res refused=0 i=0
  while [ $i -lt 160 ] && { [ $i -lt 40 ] || [ $refused -lt 10 ]; }; do
    i=$((i + 1))
    sent="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)"
    if k -n $ns set env deploy/$app_name "PODINFO_UI_MESSAGE=v8-r$i" >/dev/null 2>&1; then
      res=admitted
    else
      res=refused
      refused=$((refused + 1))
    fi
    printf '%s\t%s\t%s\tv8-r%s\n' "$sent" "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" "$res" "$i" >>"$w"
    sleep 0.5
  done
  wait_for 300 phase_is $ns $app_name Succeeded
  snap $ns e01-race
  operator_logs >"$EVIDENCE/$ns/race-operator.log" 2>&1 || true
  local last; last="$(awk -F'\t' '$3=="admitted"{v=$4} END{print v}' "$w")"
  [ -n "$last" ] || last=v8
  log "race: $(grep -c admitted "$w") admitted, $(grep -c refused "$w") refused, last admitted $last"
  check E01.6 "E01 race: some writes were refused by the lock" grep -q refused "$w"
  check E01.7 "E01 race: Flagger promoted exactly the last admitted revision" primary_is $ns $app_name "$last"
  check E01.8 "E01 race: no write sent after the gate's first 200 was admitted" \
    python3 -I "$KIND_DIR/race_report.py" "$w" "$EVIDENCE/$ns/race-operator.log" $ns $app_name
  wait_for 120 reservations_are e2e-enforce 0
}

k06_midflight_storage() { # E22, S10: a PVC added mid-rollout cannot bypass the storage preflight.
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
  set_rev $ns $app_name v9
  wait_for 90 rr_phase_is $ns "Approved|Deploying"
  wait_for 120 phase_is $ns $app_name Progressing
  check E22.1 "E22: adding a writable mount of a shared RWO claim mid-rollout is refused" patch_refused $ns $app_name '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v10"},
    {"op":"add","path":"/spec/template/spec/volumes","value":[{"name":"scratch","persistentVolumeClaim":{"claimName":"scratch"}}]},
    {"op":"add","path":"/spec/template/spec/containers/0/volumeMounts","value":[{"name":"scratch","mountPath":"/scratch"}]}]' "v10 with the shared claim during v9"
  wait_for 300 phase_is $ns $app_name Succeeded
  check E22.2 "E22: the validated v9 completes" primary_is $ns $app_name v9
  wait_for 120 reservations_are e2e-enforce 0
  # After v9 the same change is admitted and goes through the storage preflight.
  k -n $ns patch deploy $app_name --type=json -p '[
    {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"v10"},
    {"op":"add","path":"/spec/template/spec/volumes","value":[{"name":"scratch","persistentVolumeClaim":{"claimName":"scratch"}}]},
    {"op":"add","path":"/spec/template/spec/containers/0/volumeMounts","value":[{"name":"scratch","mountPath":"/scratch"}]}]'
  wait_for 90 rr_phase_is $ns Queued
  snap $ns e22-queued
  check E22.3 "E22/S10: v10 is revalidated and refused by the storage preflight" rr_reason_is $ns "SharedWritableVolume|ExclusiveVolumeConflict"
  check E22.4 "E22: no Green pod mounts the claim" green_pods_are $ns $app_name 0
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
  wait_for 120 phase_is e2e-audit db Progressing
  check E20.1 "E20: audit mode takes no revision lock (template change admitted mid-rollout)" \
    k -n e2e-audit set env deploy/db E2E_PROBE=audit
  check E20.2 "E20: audit mode creates no reservation" reservations_are e2e-audit 0
  wait_for 240 phase_is e2e-audit db Succeeded
  snap e2e-audit k08-done
  check K08.1 "S12/E20: audit mode lets Flagger promote" primary_is e2e-audit db s2
  check K08.2 "S12: the storage risk is reported as an Event" events_have e2e-audit "StorageRisk"
  check K08.3 "S12: audit request records the storage conflict" rr_storage_is e2e-audit Conflict
  wait_for 120 rr_phase_is e2e-audit Completed
  check E21.1 "E21: the promoted audit request ends Completed (not left Approved)" rr_phase_is e2e-audit Completed
  check E21.2 "E21: the request for the revision replaced mid-rollout ends Superseded" rr_exists_with_phase e2e-audit Superseded
}

scenarios() {
  local t0=$SECONDS
  k01_baseline; k02_blocked; k03_restored; k04_promotion_hold; k05_failed
  k06_midflight_no_fit; k06_race; k06_midflight_storage
  k07_storage_enforce; k08_storage_audit
  log "scenarios took $((SECONDS - t0)) s"
}

collect() {
  operator_logs >"$EVIDENCE/capacityops.log" 2>&1 || true
  k get validatingadmissionpolicies,validatingadmissionpolicybindings -o wide >"$EVIDENCE/admission.txt" 2>&1 || true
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
