#!/usr/bin/env bash
# Phase E Kind scenarios: gate security, break-glass, operator outage, HA,
# Helm lifecycle and repeated cycles, on a real cluster with real Flagger.
#
# GitHub Actions only (lib.sh kind_guard). The workflow creates the cluster,
# loads the image, runs `run.sh setup` (Flagger + the chart) and then one of:
#   phase_e.sh security   E14 E15 E16 E17 E18 E19 E11 E26 E27
#   phase_e.sh ha         E12 E13, endpoint failover, API outage, rolling upgrade
#   phase_e.sh helm       E23 E24 E25, reinstall, E30
# Results: $EVIDENCE/results.tsv (one PASS/FAIL line per check) plus snapshots.
source "$(dirname "$0")/lib.sh"
kind_guard
mkdir -p "$EVIDENCE"
RESULTS="$EVIDENCE/results.tsv"
LEASE=19f7346e.capacityops.io
ns=e2e app_name=podinfo
GATE_IP_URL="http://capacityops-gate.$OPERATOR_NS/gate"

quota() {
  k apply -f - <<EOF
apiVersion: v1
kind: ResourceQuota
metadata: {name: e2e, namespace: ${2:-e2e}}
spec:
  hard: {requests.cpu: "$1", requests.memory: 4Gi, limits.cpu: "16", limits.memory: 8Gi, pods: "30"}
EOF
  log "quota ${2:-e2e} requests.cpu=$1"
}

# start_app <ns> <name> [iterations]: a podinfo target with an initialized Canary.
start_app() {
  app "$1" "$2" v1 100m
  k -n "$1" rollout status "deploy/$2" --timeout=120s
  canary "$1" "$2" "${3:-2}"
  wait_for 180 phase_is "$1" "$2" Initialized
}

# release <ns> <name> <rev>: start a release and wait until it is analysing.
release() {
  set_rev "$1" "$2" "$3"
  wait_for 120 phase_is "$1" "$2" Progressing
}
# done_release <ns> <name>: wait for the promotion and for CapacityOps to
# release the entry (the lock lasts until then).
done_release() {
  wait_for 300 phase_is "$1" "$2" Succeeded
  [ "$1" = e2e ] && wait_for 120 reservations_are e2e-enforce 0
  return 0
}

template_change_refused() { # <ns> <name> <value>
  local out
  if out="$(k -n "$1" set env "deploy/$2" "E2E_PROBE=$3" 2>&1)"; then log "template change $1/$2 admitted"; return 1; fi
  log "template change $1/$2 refused: $out"
  grep -q "CapacityOps revision lock" <<<"$out"
}
template_change_admitted() { k -n "$1" set env "deploy/$2" "E2E_PROBE=$3" >/dev/null; }

# curl_pod <ns> <name> <sa> <labels-json>: a long-running client pod.
curl_pod() {
  k apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: $2, namespace: $1, labels: $4}
spec:
  serviceAccountName: $3
  terminationGracePeriodSeconds: 1
  containers:
    - name: c
      image: $PYTHON_IMAGE
      command: [sleep, "3600"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {cpu: 100m, memory: 64Mi}}
EOF
  k -n "$1" wait "pod/$2" --for=condition=Ready --timeout=120s
}

# gate_call <ns> <pod> <hook> <payload>: prints "<http status>" or "ERR <reason>".
gate_call() {
  k -n "$1" exec "$2" -- python3 -I -c '
import sys, urllib.request, urllib.error
req = urllib.request.Request(sys.argv[1], data=sys.argv[2].encode(), headers={"Content-Type": "application/json"})
try:
    r = urllib.request.urlopen(req, timeout=5); print(r.status, r.read().decode().strip()[:200])
except urllib.error.HTTPError as e:
    print(e.code, e.read().decode().strip()[:200])
except Exception as e:
    print("ERR", type(e).__name__, str(e)[:120])
' "$GATE_IP_URL/$3" "$4" 2>&1 | tail -1
}
payload() { echo "{\"name\":\"$app_name\",\"namespace\":\"$ns\",\"phase\":\"$1\",\"checksum\":\"$2\",\"type\":\"confirm-rollout\",\"metadata\":{}}"; }
status_is() { [ "${1%% *}" = "$2" ]; }
blocked() { [[ "$1" == ERR* ]]; }

as_user() { k --as="$1" "${@:2}"; }

# --- security: E14 E15 E16 E17 E18 E19 E11 E26 E27 -------------------------
security() {
  quota 2
  start_app $ns $app_name
  local fsa fsel
  fsa="$(k -n flagger-system get deploy flagger -o jsonpath='{.spec.template.spec.serviceAccountName}')"
  fsel="$(k -n flagger-system get deploy flagger -o jsonpath='{.spec.selector.matchLabels}')"
  log "Flagger runs as ServiceAccount $fsa with selector $fsel"
  check E14.0 "E14: chart caller settings match the Flagger install (ServiceAccount flagger)" test "$fsa" = flagger

  # E14: the authorized caller (Flagger) gets its rollout through the gate.
  release $ns $app_name v2
  done_release $ns $app_name
  check E14.1 "E14: Flagger's webhook calls succeed; v2 promoted" primary_is $ns $app_name v2
  operator_logs > "$EVIDENCE/e14-operator.log" 2>&1 || true
  check E14.2 "E14: the gate verified Flagger as the caller" grep -q 'Gate caller verified' "$EVIDENCE/e14-operator.log"
  wait_for 120 reservations_are e2e-enforce 0

  # E15: is NetworkPolicy enforced by this CNI at all? Prove it with traffic.
  k create namespace intruder
  curl_pod intruder intruder default '{app: intruder}'
  local r
  r="$(gate_call intruder intruder confirm-rollout "$(payload Progressing x)")"; log "intruder -> gate (NetworkPolicy on): $r"
  echo "intruder with NetworkPolicy: $r" >>"$EVIDENCE/gate-calls.txt"
  check E15.1 "E15: a pod in another namespace cannot reach the gate (NetworkPolicy enforced by the CNI)" blocked "$r"
  # A pod in flagger-system with Flagger's labels but another ServiceAccount
  # passes the NetworkPolicy; the gate's own verification refuses it.
  k -n flagger-system create serviceaccount impostor
  curl_pod flagger-system impostor impostor '{app.kubernetes.io/name: flagger}'
  r="$(gate_call flagger-system impostor confirm-rollout "$(payload Progressing x)")"; log "impostor -> gate: $r"
  echo "impostor (Flagger labels, other SA): $r" >>"$EVIDENCE/gate-calls.txt"
  check E15.2 "E15: Flagger-labelled pod with another ServiceAccount passes the NetworkPolicy and gets 403" status_is "$r" 403
  # Without the NetworkPolicy the application check still refuses intruders.
  install_capacityops --set networkPolicy.enabled=false
  sleep 5 # let the CNI drop the removed policy
  r="$(gate_call intruder intruder confirm-rollout "$(payload Progressing x)")"; log "intruder -> gate (NetworkPolicy off): $r"
  echo "intruder without NetworkPolicy: $r" >>"$EVIDENCE/gate-calls.txt"
  check E15.3 "E15: with the NetworkPolicy removed, an unverified pod gets 403 from the gate" status_is "$r" 403
  # E16: forged payloads from an unverified caller are refused before decoding.
  r="$(gate_call intruder intruder confirm-promotion "{\"name\":\"$app_name\",\"namespace\":\"$ns\",\"phase\":\"Promoting\"}")"
  check E16.1 "E16: forged confirm-promotion payload from an unverified pod: 403" status_is "$r" 403
  r="$(gate_call intruder intruder rollback "{\"name\":\"$app_name\",\"namespace\":\"$ns\",\"phase\":\"Progressing\"}")"
  check E16.2 "E16: forged rollback call from an unverified pod: 403 (never an abort)" status_is "$r" 403
  install_capacityops
  # E16: a replayed or stale payload from a verified caller is answered from
  # live state: no new request, no reservation, no Green pod.
  curl_pod flagger-system replayer flagger '{app.kubernetes.io/name: flagger}'
  local before; before="$(rr_count $ns)"
  r="$(gate_call flagger-system replayer confirm-rollout "$(payload Progressing stale-checksum-v1)")"; log "replayed v1 payload: $r"
  echo "replayed stale payload (verified caller): $r" >>"$EVIDENCE/gate-calls.txt"
  check E16.3 "E16: replayed stale payload creates no new ReleaseRequest" test "$(rr_count $ns)" = "$before"
  check E16.4 "E16: replayed stale payload creates no reservation" reservations_are e2e-enforce 0
  check E16.5 "E16: replayed stale payload starts no Green pod" green_pods_are $ns $app_name 0
  r="$(gate_call flagger-system replayer confirm-rollout "{\"name\":\"$app_name\",\"namespace\":\"other\",\"phase\":\"Progressing\"}")"
  check E16.6 "E16: payload naming a canary that does not exist is refused" status_is "$r" 404
  # E16/C25: a Flagger-sourced ReleaseRequest cannot be manufactured.
  check E16.7 "E16: a user cannot create a Flagger-sourced ReleaseRequest" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' apply -f - <<'EOF'
apiVersion: capacity.capacityops.io/v1alpha1
kind: ReleaseRequest
metadata: {name: forged, namespace: $ns}
spec:
  source: Flagger
  policyRef: e2e-enforce
  target: {apiVersion: apps/v1, kind: Deployment, name: $app_name}
EOF"
  # The gate cannot be bypassed by editing the Canary in an enforced namespace.
  check E16.8 "E16: removing the gate hooks from an enforced Canary is refused" \
    bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns patch canary $app_name --type=json -p '[{\"op\":\"remove\",\"path\":\"/spec/analysis/webhooks\"}]' 2>&1 | grep -q 'must call the CapacityOps gate'"
  k -n flagger-system delete pod impostor replayer --wait=false
  k delete namespace intruder --wait=false

  # E18, E17, E11: operator down during an active release; break-glass.
  k -n $ns create serviceaccount dev
  k -n $ns create serviceaccount oncall
  k create clusterrole e2e-policy-editor --verb=get,list,patch,update --resource=capacitypolicies.capacity.capacityops.io
  for u in dev oncall; do k create clusterrolebinding "e2e-$u-policy" --clusterrole=e2e-policy-editor --serviceaccount="$ns:$u"; done
  k -n $ns create rolebinding oncall-breakglass --clusterrole=capacityops-breakglass --serviceaccount="$ns:oncall"
  release $ns $app_name v3
  check E11.0 "E11: v3 is reserved and locked" template_change_refused $ns $app_name locked-1
  snap $ns e11-before
  k -n "$OPERATOR_NS" scale deploy "$OPERATOR_DEPLOY" --replicas=0
  wait_for 120 bash -c "[ -z \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get pods -l app.kubernetes.io/name=capacityops -o name)\" ]"
  log "CapacityOps stopped"
  check E11.1 "E11: with CapacityOps down the lock still refuses a new revision (fail closed for releases)" template_change_refused $ns $app_name locked-2
  check E11.2 "E11: production (primary) scales with CapacityOps down" k -n $ns scale deploy "$app_name-primary" --replicas=3
  wait_for 120 ready_is $ns "$app_name-primary" 3
  check E11.3 "E11: the scaled primary is Ready" ready_is $ns "$app_name-primary" 3
  local victim; victim="$(k -n $ns get pods -l app=$app_name-primary -o jsonpath='{.items[0].metadata.name}')"
  k -n $ns delete pod "$victim" --wait=false
  wait_for 120 ready_is $ns "$app_name-primary" 3
  check E11.4 "E11: a deleted production pod is replaced with CapacityOps down" ready_is $ns "$app_name-primary" 3
  local exp; exp="$(date -u -d '+10 minutes' +%Y-%m-%dT%H:%M:%SZ)"
  local grant="{\"name\":\"incident-1\",\"namespace\":\"$ns\",\"workload\":\"$app_name\",\"reason\":\"E17 hotfix during an outage\",\"requestedBy\":\"system:serviceaccount:$ns:%s\",\"expiresAt\":\"$exp\"}"
  # shellcheck disable=SC2059
  check E18.1 "E18: a user without breakglasses RBAC cannot add a grant" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' --as=system:serviceaccount:$ns:dev patch capacitypolicy e2e-enforce --type=json -p '[{\"op\":\"add\",\"path\":\"/spec/breakGlass\",\"value\":[$(printf "$grant" dev)]}]'"
  # shellcheck disable=SC2059
  check E18.2 "E18: a grant naming someone else as requester is refused" bash -c "! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' --as=system:serviceaccount:$ns:oncall patch capacitypolicy e2e-enforce --type=json -p '[{\"op\":\"add\",\"path\":\"/spec/breakGlass\",\"value\":[$(printf "$grant" dev)]}]'"
  check E18.3 "E18: an ordinary workload annotation does not bypass the lock" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns annotate deploy $app_name capacityops.io/break-glass=true --overwrite >/dev/null && ! kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns set env deploy/$app_name E2E_PROBE=annotated"
  # shellcheck disable=SC2059
  check E17.1 "E17: the on-call user adds a scoped, expiring grant (CapacityOps still down)" \
    as_user "system:serviceaccount:$ns:oncall" patch capacitypolicy e2e-enforce --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/breakGlass\",\"value\":[$(printf "$grant" oncall)]}]"
  check E17.2 "E17: the covered workload can be changed (hotfix v3-hotfix) with CapacityOps down" \
    k -n $ns set env deploy/$app_name PODINFO_UI_MESSAGE=v3-hotfix
  snap $ns e17-granted
  k -n "$OPERATOR_NS" scale deploy "$OPERATOR_DEPLOY" --replicas=2
  k -n "$OPERATOR_NS" rollout status deploy/"$OPERATOR_DEPLOY" --timeout=180s
  log "CapacityOps restarted"
  wait_for 60 bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.breakGlass[0].state}')\" = Active ]"
  check E17.4 "E17: the operator records the grant as Active" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.breakGlass[0].state}')\" = Active ]"
  check E17.5 "E17: audit evidence: BreakGlassActive Event on the policy" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get events -A --field-selector involvedObject.kind=CapacityPolicy -o jsonpath='{range .items[*]}{.reason}{\"\\n\"}{end}' | grep -q BreakGlassActive"
  check E17.6 "E17: v3 is superseded by the hotfix, not silently kept" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -qx Superseded"
  # The grant is removed when the incident is over; the hotfix goes through the gate.
  k patch capacitypolicy e2e-enforce --type=json -p '[{"op":"remove","path":"/spec/breakGlass"}]'
  done_release $ns $app_name
  check E17.7 "E17: the hotfix revision completes through the normal gate" primary_is $ns $app_name v3-hotfix
  wait_for 120 reservations_are e2e-enforce 0
  check E17.8 "E17: no reservation left behind" reservations_are e2e-enforce 0
  k -n $ns scale deploy "$app_name-primary" --replicas=2

  # E19: an expired grant stops covering the workload.
  release $ns $app_name v4
  exp="$(date -u -d '+40 seconds' +%Y-%m-%dT%H:%M:%SZ)"
  as_user "system:serviceaccount:$ns:oncall" patch capacitypolicy e2e-enforce --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/breakGlass\",\"value\":[{\"name\":\"short\",\"namespace\":\"$ns\",\"workload\":\"$app_name\",\"reason\":\"E19 short-lived grant\",\"requestedBy\":\"system:serviceaccount:$ns:oncall\",\"expiresAt\":\"$exp\"}]}]"
  wait_for 120 bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.breakGlass[0].state}')\" = Expired ]"
  check E19.1 "E19: the operator marks the grant Expired" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.breakGlass[0].state}')\" = Expired ]"
  check E19.2 "E19: an expired grant no longer bypasses the lock" template_change_refused $ns $app_name expired
  k patch capacitypolicy e2e-enforce --type=json -p '[{"op":"remove","path":"/spec/breakGlass"}]'
  done_release $ns $app_name
  check E19.3 "E19: v4 completes" primary_is $ns $app_name v4
  wait_for 120 reservations_are e2e-enforce 0

  # E26: unmanaged namespaces and system namespaces are not affected.
  release $ns $app_name v5
  k create namespace unmanaged
  app unmanaged web u1 50m
  k -n unmanaged rollout status deploy/web --timeout=120s
  check E26.1 "E26: unmanaged namespace: template change admitted while e2e is locked" k -n unmanaged set env deploy/web PODINFO_UI_MESSAGE=u2
  check E26.2 "E26: unmanaged namespace: delete admitted" k -n unmanaged delete deploy web --wait=false
  check E26.3 "E26: no ReleaseRequest is created in the unmanaged namespace" test "$(rr_count unmanaged)" = 0
  check E26.4 "E26: kube-system Deployment change admitted (dry-run)" k -n kube-system set env deploy/coredns E2E_PROBE=1 --dry-run=server
  done_release $ns $app_name
  wait_for 120 reservations_are e2e-enforce 0

  # E27: production recovery with insufficient quota. CapacityOps does not
  # guard pods or scaling: a crashed production pod is replaced if quota
  # allows it, exactly as without CapacityOps.
  quota 200m
  victim="$(k -n $ns get pods -l app=$app_name-primary -o jsonpath='{.items[0].metadata.name}')"
  k -n $ns delete pod "$victim" --wait=false
  wait_for 120 ready_is $ns "$app_name-primary" 2
  check E27.1 "E27: a production pod is replaced with the quota fully used" ready_is $ns "$app_name-primary" 2
  check E27.2 "E27: the production primary can be rolled back (template change on the unlocked primary)" \
    k -n $ns rollout undo deploy/"$app_name-primary" --dry-run=server
  snap $ns e27-done
  quota 2
}

# --- ha: E12 E13, endpoint failover, API outage, rolling upgrade -----------
leader() { k -n "$OPERATOR_NS" get lease "$LEASE" -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1; }
# ledger_owners lists the ReleaseRequests (ns/name) that hold an entry in a policy's ledger.
ledger_owners() { k get capacitypolicy "$1" -o jsonpath='{range .status.reservations[*]}{.request.namespace}/{.request.name}{"\n"}{end}'; }
# reservations_survived: every owner listed in $2 still holds its entry in policy $1,
# or its request has Completed (a legitimate release); and no owner holds two entries.
reservations_survived() {
  local now owner
  now="$(ledger_owners "$1")"
  [ -z "$(sort <<<"$now" | uniq -d)" ] || return 1
  while read -r owner; do
    [ -n "$owner" ] || continue
    grep -qx "$owner" <<<"$now" && continue
    [ "$(k -n "${owner%%/*}" get releaserequest "${owner#*/}" -o jsonpath='{.status.phase}')" = Completed ] || return 1
  done <"$2"
}
operator_pods() { k -n "$OPERATOR_NS" get pods -l app.kubernetes.io/name=capacityops -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'; }
ha_policy() {
  k apply -f - <<EOF
apiVersion: capacity.capacityops.io/v1alpha1
kind: CapacityPolicy
metadata: {name: e2e-ha}
spec:
  namespaceSelector: {matchLabels: {e2e.capacityops.io/mode: ha}}
  mode: enforce
  hpaProtection: {mode: NextScaleUp}
  promotion: {reserve: true}
  maxConcurrentRollouts: 3
  queueTimeout: 15m
  approvalTTL: 10m
EOF
  k create namespace ha
  k label namespace ha e2e.capacityops.io/mode=ha
}

ha() {
  ha_policy
  # Three apps at 100m x 2 pods each: production 600m. Each release adds two
  # Green pods (200m) and promotion one surge pod (100m) per app, so with
  # 1300m at most two releases fit together (600 + 2 x 350 = 1300).
  quota 1300m ha
  for a in a b c; do start_app ha "$a"; done
  check E13.0 "E13: two CapacityOps replicas are Ready" ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 2
  for a in a b c; do set_rev ha "$a" v2 & done; wait
  wait_for 120 bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n ha get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -cE '^(Approved|Deploying)\$')\" = 2 ]"
  snap ha e13-contended
  local approved queued
  approved="$(k -n ha get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -cE '^(Approved|Deploying)$' || true)"
  queued="$(k -n ha get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -cx Queued || true)"
  log "HA contention: approved=$approved queued=$queued"
  check E13.1 "E13: three concurrent releases against room for two: exactly two approved" test "$approved" = 2
  check E13.2 "E13: the third is queued" test "$queued" = 1
  check E13.3 "E13: the ledger holds exactly two reservations (no double booking)" reservations_are e2e-ha 2
  check E13.4 "E13: both replicas answered gate calls" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS logs -l app.kubernetes.io/name=capacityops --tail=-1 --prefix | grep 'Gate answered' | cut -d' ' -f1 | sort -u | wc -l)\" = 2 ]"
  check E13.5 "E13: no quota-rejected pod creation" no_events ha FailedCreate

  # E12: kill the leader while two reservations are active.
  ledger_owners e2e-ha >"$EVIDENCE/e12-owners-before.txt"
  local old; old="$(leader)"; log "leader is $old; ledger owners: $(tr '\n' ' ' <"$EVIDENCE/e12-owners-before.txt")"
  k -n "$OPERATOR_NS" delete pod "$old" --wait=false
  wait_for 120 bash -c "l=\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get lease $LEASE -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1); [ -n \"\$l\" ] && [ \"\$l\" != '$old' ]"
  log "new leader is $(leader)"
  check E12.1 "E12: a new leader takes over after the leader pod is killed" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get lease $LEASE -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1)\" != '$old' ]"
  ledger_owners e2e-ha >"$EVIDENCE/e12-owners-after.txt"
  check E12.2 "E12: the reservations held before the leader change survive it (or their release completed); none duplicated" \
    reservations_survived e2e-ha "$EVIDENCE/e12-owners-before.txt"
  # Non-leader failure: the gate Service keeps answering through the other replica.
  local other; other="$(operator_pods | grep -v "$(leader)" | head -1)"
  [ -n "$other" ] && k -n "$OPERATOR_NS" delete pod "$other" --wait=false
  for a in a b c; do wait_for 420 phase_is ha "$a" Succeeded; done
  snap ha e12-done
  check E12.3 "E12/E13: all three releases complete (the queued one after the others)" bash -c "for a in a b c; do [ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n ha get deploy \$a-primary -o jsonpath='{.spec.template.spec.containers[0].env[0].value}')\" = v2 ] || exit 1; done"
  wait_for 120 reservations_are e2e-ha 0
  check E12.4 "E12: every reservation released; none duplicated or leaked" reservations_are e2e-ha 0
  check E12.5 "E12: three ReleaseRequests, all Completed" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n ha get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{\"\\n\"}{end}' | grep -cx Completed)\" = 3 ]"

  # Kubernetes API unavailable during an active release.
  set_rev ha a v3
  wait_for 120 phase_is ha a Progressing
  wait_for 60 reservations_are e2e-ha 1
  local node; node="$(kind get nodes --name "$CLUSTER" | head -1)"
  log "stopping the API server on $node for 45 s"
  docker exec "$node" mv /etc/kubernetes/manifests/kube-apiserver.yaml /root/kube-apiserver.yaml
  sleep 45
  docker exec "$node" mv /root/kube-apiserver.yaml /etc/kubernetes/manifests/kube-apiserver.yaml
  wait_for 240 k get --raw=/readyz
  log "API server back"
  wait_for 240 ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 2
  check API.1 "API outage: CapacityOps is Ready again after the API server returns" ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 2
  check API.2 "API outage: the active reservation survives" reservations_are e2e-ha 1
  # Right after an API server start the policy may not yet resolve its paramKind
  # (CRD discovery): it then fails closed with a configuration error instead of
  # the lock message (R38). Measure that window; nothing may be admitted in it.
  local t0=$SECONDS n0; n0="$(grep -c 'template change ha/a admitted' "$EVIDENCE/steps.log" || true)"
  wait_for 120 template_change_refused ha a after-outage
  log "API outage: the lock answered with its own message $((SECONDS - t0)) s after the API server was ready"
  check API.3 "API outage: the lock still holds after recovery" template_change_refused ha a after-outage
  check API.3a "API outage: no template change of the locked target was admitted while the policy recovered" \
    test "$(grep -c 'template change ha/a admitted' "$EVIDENCE/steps.log" || true)" = "$n0"
  check API.4 "API outage: production kept serving (primary Ready)" ready_is ha a-primary 2
  wait_for 300 phase_is ha a Succeeded
  check API.5 "API outage: the release completes afterwards" primary_is ha a v3
  wait_for 120 reservations_are e2e-ha 0
  k -n "$OPERATOR_NS" get pods -o wide >"$EVIDENCE/api-outage-pods.txt" 2>&1 || true

  # Rolling operator upgrade during an active release.
  set_rev ha b v3
  wait_for 120 phase_is ha b Progressing
  install_capacityops --set podAnnotations.e2e/upgrade=rolling
  check UPG.1 "Rolling upgrade: both replicas replaced and Ready" ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 2
  check UPG.2 "Rolling upgrade: the lock held throughout (checked after)" template_change_refused ha b after-upgrade
  wait_for 300 phase_is ha b Succeeded
  check UPG.3 "Rolling upgrade: the release completes" primary_is ha b v3
  wait_for 120 reservations_are e2e-ha 0
  check UPG.4 "Rolling upgrade: no reservation leaked" reservations_are e2e-ha 0
}

# --- helm: E23 E24 E25, reinstall, E30 ---------------------------------------
helm_rev() { h -n "$OPERATOR_NS" history capacityops -o json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)[-1]["revision"])'; }
helm_status_is() { [ "$(h -n "$OPERATOR_NS" status capacityops -o json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["info"]["status"])')" = "$1" ]; }
vap_count() { k get validatingadmissionpolicies -l app.kubernetes.io/instance=capacityops --no-headers 2>/dev/null | wc -l | tr -d ' '; }

helm_lifecycle() {
  quota 2
  start_app $ns $app_name
  h -n "$OPERATOR_NS" get manifest capacityops >"$EVIDENCE/helm-manifest.yaml"
  check E23.1 "E23: fresh install deployed" helm_status_is deployed
  check E23.2 "E23: four admission policies installed (revision-lock, require-gate, status-integrity, breakglass)" test "$(vap_count)" = 4
  check E23.3 "E23: CRDs carry helm.sh/resource-policy: keep" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get crd releaserequests.capacity.capacityops.io -o jsonpath='{.metadata.annotations.helm\\.sh/resource-policy}' | grep -qx keep"
  check E23.4 "E23: the operator runs as non-root with a read-only root file system" bash -c "kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get deploy $OPERATOR_DEPLOY -o jsonpath='{.spec.template.spec.securityContext.runAsNonRoot} {.spec.template.spec.containers[0].securityContext.readOnlyRootFilesystem}' | grep -qx 'true true'"
  release $ns $app_name v2
  done_release $ns $app_name
  check E23.5 "E23: a release completes on the fresh install" primary_is $ns $app_name v2
  wait_for 120 reservations_are e2e-enforce 0

  # E24: configuration change, upgrade, failed upgrade, rollback.
  install_capacityops --set replicaCount=3
  check E24.1 "E24: configuration change (3 replicas) applied" ready_is "$OPERATOR_NS" "$OPERATOR_DEPLOY" 3
  local good; good="$(helm_rev)"
  k -n "$OPERATOR_NS" get pods -o wide >"$EVIDENCE/helm-before-failed-upgrade.txt"
  if h upgrade capacityops "$CHART" -n "$OPERATOR_NS" --reuse-values --set image.tag=does-not-exist --wait --timeout 60s; then
    log "unexpected: the broken upgrade succeeded"
  fi
  check E24.2 "E24: an upgrade to a missing image fails" helm_status_is failed
  check E24.3 "E24: the old replicas keep serving during the failed upgrade (maxUnavailable 0)" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $OPERATOR_NS get deploy $OPERATOR_DEPLOY -o jsonpath='{.status.readyReplicas}')\" -ge 3 ]"
  release $ns $app_name v3
  check E24.4 "E24: releases are still gated during the failed upgrade" template_change_refused $ns $app_name during-failed-upgrade
  h rollback capacityops "$good" -n "$OPERATOR_NS" --wait --timeout 3m
  k -n "$OPERATOR_NS" rollout status deploy/"$OPERATOR_DEPLOY" --timeout=180s
  check E24.5 "E24: helm rollback restores a healthy release" helm_status_is deployed
  done_release $ns $app_name
  check E24.6 "E24: the release in flight completes after the rollback" primary_is $ns $app_name v3
  wait_for 120 reservations_are e2e-enforce 0
  install_capacityops --set replicaCount=2

  # E25: uninstall during an active release.
  release $ns $app_name v4
  check E25.0 "E25: v4 is locked before the uninstall" template_change_refused $ns $app_name before-uninstall
  snap $ns e25-before-uninstall
  h uninstall capacityops -n "$OPERATOR_NS" --wait --timeout 3m
  check E25.1 "E25: no admission policy is left behind" test "$(vap_count)" = 0
  check E25.2 "E25: no policy binding is left behind" bash -c "[ -z \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get validatingadmissionpolicybindings -o name | grep capacityops)\" ]"
  wait_for 30 template_change_admitted $ns $app_name after-uninstall
  check E25.3 "E25: nothing blocks production changes after uninstall" template_change_admitted $ns $app_name after-uninstall-2
  check E25.4 "E25: the CRDs are kept" k get crd capacitypolicies.capacity.capacityops.io releaserequests.capacity.capacityops.io
  check E25.5 "E25: CapacityPolicies, ReleaseRequests and the ledger are kept" bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.reservationCount}')\" != '' ]"
  check E25.6 "E25: managed workloads are untouched" ready_is $ns "$app_name-primary" 2
  snap $ns e25-after-uninstall
  # Reinstall: the operator resumes from the ledger it left.
  install_capacityops
  check E25.7 "Reinstall: deployed and Ready" helm_status_is deployed
  # The revision applied while CapacityOps was gone is unauthorized when it
  # returns: Flagger either finishes it (if it promotes before reaching the
  # rollback hook) or the hook aborts it (enforce mode). Either way nothing
  # may stay reserved or locked.
  wait_for 300 phase_is $ns $app_name 'Succeeded|Failed'
  log "after reinstall the Canary ended $(k -n $ns get canary $app_name -o jsonpath='{.status.phase}')"
  wait_for 180 reservations_are e2e-enforce 0
  check E25.8 "Reinstall: the release changed during the uninstall ends (promoted or aborted), ledger cleaned" reservations_are e2e-enforce 0
  check E25.9 "Reinstall: no lock is left on the target (server-side dry run through admission)" \
    k -n $ns set env deploy/$app_name E2E_PROBE=after-reinstall --dry-run=server
  snap $ns e25-reinstalled

  # E30: repeated cycles leave no lock or reservation behind.
  local i before; before="$(rr_count $ns)"
  for i in 1 2 3 4 5; do
    release $ns $app_name "c$i"
    done_release $ns $app_name
    wait_for 120 reservations_are e2e-enforce 0
    check "E30.$i" "E30: cycle $i promoted, reservation released, lock lifted" \
      bash -c "[ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' -n $ns get deploy $app_name-primary -o jsonpath='{.spec.template.spec.containers[0].env[0].value}')\" = c$i ] && [ \"\$(kubectl --kubeconfig '$KUBECONFIG' --context '$CTX' get capacitypolicy e2e-enforce -o jsonpath='{.status.reservationCount}')\" = '' ]"
  done
  check E30.6 "E30: one ReleaseRequest per cycle, all Completed" test "$(rr_count $ns)" = "$((before + 5))"
  check E30.7 "E30: the lock is lifted after the last cycle" template_change_admitted $ns $app_name after-cycles
  snap $ns e30-done
}

collect() {
  operator_logs >"$EVIDENCE/capacityops.log" 2>&1 || true
  k -n flagger-system logs deploy/flagger --tail=-1 >"$EVIDENCE/flagger.log" 2>&1 || true
  k get releaserequests -A -o wide >"$EVIDENCE/releaserequests.txt" 2>&1 || true
  k get capacitypolicies -o yaml >"$EVIDENCE/capacitypolicies.yaml" 2>&1 || true
  k get validatingadmissionpolicies,validatingadmissionpolicybindings -o wide >"$EVIDENCE/admission.txt" 2>&1 || true
  k get events -A --sort-by=.lastTimestamp >"$EVIDENCE/events.txt" 2>&1 || true
  k -n "$OPERATOR_NS" get pods,lease -o wide >"$EVIDENCE/operator.txt" 2>&1 || true
}

case "${1:-}" in
  security) security ;;
  ha) ha ;;
  helm) helm_lifecycle ;;
  collect) collect; exit 0 ;;
  *) die "usage: phase_e.sh security|ha|helm|collect" ;;
esac
collect
echo "failed checks: $FAILED"
[ "$FAILED" -eq 0 ]
