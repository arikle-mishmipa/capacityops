#!/usr/bin/env bash
# Shared helpers for the CapacityOps Kind lab. Source it, do not execute it.
# Every kubectl/helm call goes through k()/h(), which pin an isolated kubeconfig
# AND the kind context, so the user's default kubeconfig is never read or written.
set -euo pipefail

LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=versions.env
source "$LAB_DIR/versions.env"
# shellcheck source=guard.sh
source "$LAB_DIR/guard.sh"
# Refuse early (before any kind or kubectl call) if versions.env names any
# cluster other than the lab cluster.
lab_guard_name "$CLUSTER_NAME" || { echo "ERROR: refusing to continue" >&2; exit 1; }
OUT_ROOT="$LAB_DIR/out"
export KUBECONFIG="$OUT_ROOT/kubeconfig"
export HELM_CACHE_HOME="$OUT_ROOT/helm/cache" HELM_CONFIG_HOME="$OUT_ROOT/helm/config" HELM_DATA_HOME="$OUT_ROOT/helm/data"
CTX="kind-$CLUSTER_NAME"
NS=lab
TOOLS_NS=lab-tools
OUT=""
OBSERVER_PID=""

k() { kubectl --kubeconfig "$KUBECONFIG" --context "$CTX" "$@"; }
h() { helm --kubeconfig "$KUBECONFIG" --kube-context "$CTX" "$@"; }
die() { echo "ERROR: $*" >&2; exit 1; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
log() { local line; line="$(now) $*"; echo "$line"; if [ -n "$OUT" ]; then echo "$line" >>"$OUT/steps.log"; fi; }

# guard: verify the lab kubeconfig and the API server that answers are the lab
# cluster's (see guard.sh). Every experiment calls it before touching anything.
guard() {
  [ -s "$KUBECONFIG" ] || die "lab kubeconfig missing; run lab/kind/up.sh"
  local contexts current server nodes
  contexts="$(kubectl --kubeconfig "$KUBECONFIG" config get-contexts -o name | tr '\n' ' ')"
  current="$(kubectl --kubeconfig "$KUBECONFIG" config current-context 2>/dev/null || true)"
  server="$(k config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
  nodes="$(k get nodes -o jsonpath='{.items[*].metadata.name}' 2>/dev/null || true)"
  lab_guard_check "$CLUSTER_NAME" "$KUBECONFIG" "$OUT_ROOT/kubeconfig" "$contexts" "$current" "$server" "$nodes" ||
    die "refusing to continue: the lab kubeconfig does not identify the lab cluster"
}

# hook <type> <http-code>: set what the recorder answers for a Flagger hook type.
hook() { k -n "$TOOLS_NS" exec deploy/hookrec -- sh -c "mkdir -p /tmp/codes && echo $2 > /tmp/codes/$1"; log "hook $1 now returns $2"; }
hooks_reset() { k -n "$TOOLS_NS" exec deploy/hookrec -- sh -c 'rm -rf /tmp/codes'; }

canary_phase() { k -n "$NS" get canary podinfo -o jsonpath='{.status.phase}' 2>/dev/null || true; }

# wait_phase <regex> <timeout-seconds>
wait_phase() {
  local want="$1" end=$((SECONDS + $2)) p=""
  while [ "$SECONDS" -lt "$end" ]; do
    p="$(canary_phase)"
    if grep -Eq "^($want)$" <<<"$p"; then log "canary phase=$p"; return 0; fi
    sleep 2
  done
  log "TIMEOUT waiting for phase $want (last: $p)"
  return 1
}

hold() { log "observing for $1s"; sleep "$1"; }

quota_used_cpu() { k -n "$NS" get resourcequota lab-quota -o jsonpath='{.status.used.requests\.cpu}'; }
set_quota() {
  k -n "$NS" patch resourcequota lab-quota --type merge -p "{\"spec\":{\"hard\":{\"requests.cpu\":\"$1\"}}}" >/dev/null
  log "quota requests.cpu hard=$1"
}

# render <template>: substitute __VAR__ placeholders from the environment.
render() {
  sed -e "s#__PODINFO_IMAGE__#$PODINFO_IMAGE#g" \
    -e "s#__REPLICAS_LINE__#${REPLICAS:+replicas: $REPLICAS}#g" \
    -e "s#__MAX_SURGE__#${MAX_SURGE:-25%}#g" \
    -e "s#__MAX_UNAVAILABLE__#${MAX_UNAVAILABLE:-25%}#g" \
    -e "s#__DEPLOY_PD__#${DEPLOY_PD:-600}#g" \
    -e "s#__CANARY_PD__#${CANARY_PD:-60}#g" \
    -e "s#__ITERATIONS__#${ITERATIONS:-3}#g" \
    -e "s#__HPA_MIN__#${HPA_MIN:-2}#g" \
    -e "s#__HPA_MAX__#${HPA_MAX:-4}#g" \
    -e "s#__REVISION__#${REVISION:-rev-a}#g" \
    "$LAB_DIR/manifests/$1"
}

reset_namespace() {
  if k get namespace "$NS" >/dev/null 2>&1; then
    # Delete the Canary first so Flagger releases its finalizers while it can.
    k -n "$NS" delete canary --all --timeout=60s >/dev/null 2>&1 || true
    k delete namespace "$NS" --wait=true --timeout=120s >/dev/null
  fi
}

# setup_app: fresh namespace with a generous quota, Podinfo and an initialized Canary.
# Env: REPLICAS MAX_SURGE MAX_UNAVAILABLE DEPLOY_PD CANARY_PD ITERATIONS
#      HPA=1 HPA_MIN HPA_MAX PRIMARY_MIN (primaryScalerReplicas.minReplicas)
setup_app() {
  reset_namespace
  hooks_reset
  k create namespace "$NS" >/dev/null
  k apply -f "$LAB_DIR/manifests/quota.yaml" >/dev/null
  REPLICAS="${REPLICAS:-2}" render app.yaml | k apply -f - >/dev/null
  if [ "${HPA:-0}" = 1 ]; then render hpa.yaml | k apply -f - >/dev/null; fi
  k -n "$NS" rollout status deploy/podinfo --timeout=180s >/dev/null
  local canary
  canary="$(render canary.yaml)"
  if [ "${HPA:-0}" = 1 ]; then
    local ref='  autoscalerRef: {apiVersion: autoscaling/v2, kind: HorizontalPodAutoscaler, name: podinfo'
    if [ -n "${PRIMARY_MIN:-}" ]; then ref="$ref, primaryScalerReplicas: {minReplicas: $PRIMARY_MIN, maxReplicas: ${HPA_MAX:-4}}"; fi
    canary="$(printf '%s\n' "$canary" | sed "s#^  \# autoscalerRef\$#$ref}#")"
  fi
  printf '%s\n' "$canary" | k apply -f - >/dev/null
  wait_phase Initialized 180
  k -n "$NS" rollout status deploy/podinfo-primary --timeout=180s >/dev/null
  k -n "$NS" wait --for=delete pod -l app=podinfo --timeout=90s >/dev/null 2>&1 || true
}

# new_revision <name>: change only the pod template (replicas untouched).
new_revision() { k -n "$NS" set env deploy/podinfo "PODINFO_UI_MESSAGE=$1" >/dev/null; log "applied new revision $1"; }

# observe_start <experiment-id>: record watch streams until observe_stop.
observe_start() {
  OUT="$OUT_ROOT/$1"
  rm -rf "$OUT"; mkdir -p "$OUT"
  OBS_SINCE="$(now)"
  python3 "$LAB_DIR/observe.py" --kubeconfig "$KUBECONFIG" --context "$CTX" --namespace "$NS" --out "$OUT/watch.jsonl" &
  OBSERVER_PID=$!
  sleep 3
  log "observation started: $1 (quota used requests.cpu=$(quota_used_cpu))"
}

observe_stop() {
  [ -n "$OBSERVER_PID" ] || return 0
  log "observation finished (phase=$(canary_phase), quota used requests.cpu=$(quota_used_cpu))"
  kill "$OBSERVER_PID" 2>/dev/null || true
  wait "$OBSERVER_PID" 2>/dev/null || true
  OBSERVER_PID=""
  k -n "$TOOLS_NS" logs deploy/hookrec --since-time="$OBS_SINCE" >"$OUT/hooks.jsonl" || true
  k -n flagger-system logs deploy/flagger --since-time="$OBS_SINCE" >"$OUT/flagger.log" || true
  {
    echo "## quota"; k -n "$NS" describe resourcequota lab-quota
    echo "## workloads"; k -n "$NS" get deploy,rs,pods,hpa,canary -o wide
    echo "## events"; k -n "$NS" get events --sort-by=.lastTimestamp
  } >"$OUT/final-state.txt" 2>&1 || true
  python3 "$LAB_DIR/report.py" "$OUT"
  OUT=""
}
trap 'observe_stop' EXIT
