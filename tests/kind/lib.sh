#!/usr/bin/env bash
# Helpers for the Phase D Kind scenarios. Source it, do not execute it.
#
# These scenarios run ONLY on GitHub-hosted runners (D19, Phase D approval):
# the guard below refuses to run anywhere else, so a developer machine with
# other clusters is never touched. Every kubectl and helm call pins the
# dedicated kubeconfig and context.
set -euo pipefail

KIND_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "$KIND_DIR/../.." && pwd)"
# shellcheck source=../../lab/kind/versions.env
source "$REPO_DIR/lab/kind/versions.env"
CLUSTER="${KIND_CLUSTER:-capacityops-test-e2e}"
CTX="kind-$CLUSTER"
OUT_ROOT="$KIND_DIR/out"
export KUBECONFIG="$OUT_ROOT/kubeconfig"
EVIDENCE="${EVIDENCE:-$OUT_ROOT/evidence}"
GATE="http://capacityops-gate.capacityops-system/gate"
# shellcheck disable=SC2034 # used by run.sh
OPERATOR_NS=capacityops-system
# The Helm release and its Deployment (chart fullname).
OPERATOR_DEPLOY=capacityops
IMG="${IMG:-capacityops:e2e}"
CHART="$REPO_DIR/charts/capacityops"

die() { echo "ERROR: $*" >&2; exit 1; }

# kind_guard refuses unless this is a GitHub-hosted runner and the cluster is
# a dedicated CapacityOps e2e cluster with its own kubeconfig.
kind_guard() {
  [ "${GITHUB_ACTIONS:-}" = "true" ] || die "Kind scenarios run only in GitHub Actions"
  [ "${RUNNER_ENVIRONMENT:-github-hosted}" = "github-hosted" ] || die "refusing: not a GitHub-hosted runner"
  case "$CLUSTER" in capacityops-test-e2e|capacityops-test-e2e-*) ;; *) die "refusing cluster $CLUSTER" ;; esac
  if [ -s "$KUBECONFIG" ]; then
    local contexts
    contexts="$(kubectl --kubeconfig "$KUBECONFIG" config get-contexts -o name | tr '\n' ' ')"
    [ "$contexts" = "$CTX " ] || die "refusing: kubeconfig holds [$contexts], want only $CTX"
  fi
}

k() { kubectl --kubeconfig "$KUBECONFIG" --context "$CTX" "$@"; }
h() { helm --kubeconfig "$KUBECONFIG" --kube-context "$CTX" "$@"; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
log() { local line; line="$(now) $*"; echo "$line"; echo "$line" >>"$EVIDENCE/steps.log"; }

RESULTS=""
FAILED=0
# check <id> <description> <command...>: record PASS or FAIL; never aborts.
check() {
  local id="$1" what="$2"; shift 2
  if "$@" >/dev/null 2>&1; then
    printf '%s\tPASS\t%s\n' "$id" "$what" | tee -a "$RESULTS"
  else
    printf '%s\tFAIL\t%s\n' "$id" "$what" | tee -a "$RESULTS"
    FAILED=$((FAILED + 1))
  fi
}

# wait_for <timeout-seconds> <command...>: poll every 2 s until the command
# succeeds. A timeout is logged, not fatal: the check that follows records it.
wait_for() {
  local limit="$1" end=$((SECONDS + $1)); shift
  while [ "$SECONDS" -lt "$end" ]; do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  log "timeout after ${limit}s waiting for: $*"
}

# install_capacityops [helm args...]: install or upgrade the chart with the
# e2e image (loaded into Kind, never pulled) and wait for the rollout.
install_capacityops() {
  h upgrade --install capacityops "$CHART" --namespace "$OPERATOR_NS" --create-namespace \
    --set image.repository="${IMG%:*}" --set image.tag="${IMG##*:}" --set image.pullPolicy=Never \
    --set logging.level=debug --wait --timeout 5m "$@"
  k -n "$OPERATOR_NS" rollout status "deploy/$OPERATOR_DEPLOY" --timeout=180s
}
operator_logs() { k -n "$OPERATOR_NS" logs -l app.kubernetes.io/name=capacityops --tail=-1 --prefix --max-log-requests 10; }

phase_is() { [[ "$(k -n "$1" get canary "$2" -o jsonpath='{.status.phase}' 2>/dev/null)" =~ ^($3)$ ]]; }
replicas_of() { k -n "$1" get deploy "$2" -o jsonpath='{.spec.replicas}'; }
green_pods() { k -n "$1" get pods -l "app=$2" --no-headers 2>/dev/null | grep -vc -- "-primary-" || true; }
primary_rev() { k -n "$1" get deploy "$2-primary" -o jsonpath='{.spec.template.spec.containers[0].env[0].value}'; }
# reservationCount is omitted from status when it is zero.
policy_reservations() { local n; n="$(k get capacitypolicy "$1" -o jsonpath='{.status.reservationCount}')"; echo "${n:-0}"; }
# Predicates for wait_for and check: each re-reads the cluster on every call.
reservations_are() { [ "$(policy_reservations "$1")" = "$2" ]; }
primary_is() { [ "$(primary_rev "$1" "$2")" = "$3" ]; }
replicas_are() { [ "$(replicas_of "$1" "$2")" = "$3" ]; }
ready_is() { [ "$(k -n "$1" get deploy "$2" -o jsonpath='{.status.readyReplicas}')" = "$3" ]; }
green_pods_are() { [ "$(green_pods "$1" "$2")" = "$3" ]; }
rr_decision_is() { [ "$(rr_field "$1" '{.status.decision}')" = "$2" ]; }
rr_storage_is() { [ "$(rr_field "$1" '{.status.storage.decision}')" = "$2" ]; }

# rr_named <ns>: the newest Flagger ReleaseRequest; rr_field <ns> <jsonpath>: one of its fields.
rr_named() {
  k -n "$1" get releaserequests -l "capacityops.io/source=flagger" \
    -o jsonpath="{range .items[*]}{.metadata.creationTimestamp} {.metadata.name}{'\n'}{end}" |
    sort | tail -1 | cut -d' ' -f2
}
rr_field() { local n; n="$(rr_named "$1")"; [ -n "$n" ] && k -n "$1" get releaserequest "$n" -o jsonpath="$2"; }
rr_phase_is() { [[ "$(rr_field "$1" '{.status.phase}')" =~ ^($2)$ ]]; }
rr_reason_is() { [[ "$(rr_field "$1" '{.status.reasonCode}')" =~ ^($2)$ ]]; }
rr_count() { k -n "$1" get releaserequests --no-headers 2>/dev/null | wc -l | tr -d ' '; }
events_have() { grep -Eq "$2" <<<"$(k -n "$1" get events -o jsonpath='{range .items[*]}{.reason} {.message}{"\n"}{end}')"; }
no_events() { ! events_have "$@"; }
quota_used() { k -n "$1" get resourcequota "$2" -o jsonpath="{.status.used['$3']}"; }

# snap <ns> <label>: write the evidence the brief asks for at this moment.
snap() {
  local ns="$1" d="$EVIDENCE/$1/$2"
  mkdir -p "$d"
  {
    echo "# $(now)"
    k -n "$ns" get canary -o wide 2>&1 || true
    echo; k -n "$ns" get releaserequests -o wide 2>&1 || true
    echo; k -n "$ns" get deploy,rs -o wide 2>&1 || true
    echo; k -n "$ns" get pods -o wide 2>&1 || true
    echo; k -n "$ns" get resourcequota -o wide 2>&1 || true
    echo; k -n "$ns" get pvc 2>&1 || true
    echo; k get capacitypolicies 2>&1 || true
  } >"$d/summary.txt"
  k -n "$ns" get releaserequests -o yaml >"$d/releaserequests.yaml" 2>&1 || true
  k -n "$ns" get canary -o yaml >"$d/canary.yaml" 2>&1 || true
  k -n "$ns" get resourcequota -o yaml >"$d/quota.yaml" 2>&1 || true
  k get capacitypolicies -o yaml >"$d/capacitypolicies.yaml" 2>&1 || true
  k -n "$ns" get events --sort-by=.lastTimestamp \
    -o custom-columns=TIME:.lastTimestamp,TYPE:.type,REASON:.reason,OBJECT:.involvedObject.name,MESSAGE:.message \
    >"$d/events.txt" 2>&1 || true
  log "snapshot $ns/$2"
}

# app <ns> <name> <revision> <cpu-request> [volume yaml]: apply the target Deployment.
app() {
  local ns="$1" name="$2" rev="$3" cpu="$4" vol="${5:-}"
  local volumes="" mounts=""
  if [ -n "$vol" ]; then
    volumes="      volumes: [{name: data, persistentVolumeClaim: {claimName: $vol}}]"
    mounts="          volumeMounts: [{name: data, mountPath: /data}]"
  fi
  k apply -f - <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: $name, namespace: $ns}
spec:
  replicas: 2
  # Short deadline: Flagger fails a stuck Green only when the Deployment
  # reports ProgressDeadlineExceeded (Flagger v1.45.0 deployment_ready.go).
  progressDeadlineSeconds: 60
  selector: {matchLabels: {app: $name}}
  template:
    metadata: {labels: {app: $name}}
    spec:
      terminationGracePeriodSeconds: 5
$volumes
      containers:
        - name: podinfo
          image: $PODINFO_IMAGE
          env: [{name: PODINFO_UI_MESSAGE, value: "$rev"}]
          ports: [{name: http, containerPort: 9898}]
          readinessProbe: {httpGet: {path: /readyz, port: http}, periodSeconds: 2}
          resources:
            requests: {cpu: $cpu, memory: 32Mi}
            limits: {cpu: $cpu, memory: 64Mi}
$mounts
EOF
}

# canary <ns> <name> <iterations> [extra webhook yaml lines]
canary() {
  local ns="$1" name="$2" iterations="$3" extra="${4:-}"
  k apply -f - <<EOF
apiVersion: flagger.app/v1beta1
kind: Canary
metadata: {name: $name, namespace: $ns}
spec:
  provider: kubernetes
  targetRef: {apiVersion: apps/v1, kind: Deployment, name: $name}
  progressDeadlineSeconds: 120
  service: {port: 9898}
  analysis:
    interval: 10s
    threshold: 2
    iterations: $iterations
    webhooks:
      - {name: capacity-gate, type: confirm-rollout, url: $GATE/confirm-rollout}
      - {name: capacity-promotion, type: confirm-promotion, url: $GATE/confirm-promotion}
      - {name: capacity-abort, type: rollback, url: $GATE/rollback}
$extra
EOF
}

# set_rev <ns> <name> <revision>: start a new release by changing the pod template.
set_rev() {
  k -n "$1" set env "deploy/$2" "PODINFO_UI_MESSAGE=$3" >/dev/null
  log "release $1/$2 -> $3"
}
rr_exists_with_phase() { grep -qx "$2" <<<"$(k -n "$1" get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}')"; }
rr_phase_count_is() { [ "$(k -n "$1" get releaserequests -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -cx "$2")" = "$3" ]; }
