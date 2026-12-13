#!/usr/bin/env bash
# Phase E Kind scenarios E02 and E03: FluxCD delivers a new revision while
# CapacityOps holds the revision lock for the active release.
#
# GitHub Actions only (lib.sh kind_guard). Needs the flux CLI (pinned and
# checksum-verified by the workflow) and `run.sh setup` (Flagger + chart).
# Flux reads an OCI artifact from a registry inside the cluster: no Git
# repository is written, no external service is used.
source "$(dirname "$0")/lib.sh"
kind_guard
mkdir -p "$EVIDENCE"
RESULTS="$EVIDENCE/results.tsv"
REGISTRY_IMAGE=registry:3@sha256:478f5cb50b0be69cec368703677c25cfc92f69b47dc35ad0d79f797f461f00d2
ns=e2e-flux app_name=podinfo
SRC="$OUT_ROOT/flux-src"
PF_PID=""

registry() {
  k create namespace registry
  k -n registry create deployment registry --image="$REGISTRY_IMAGE" --port=5000
  k -n registry expose deployment registry --port=5000
  k -n registry rollout status deploy/registry --timeout=120s
  k -n registry port-forward svc/registry 5000:5000 >"$EVIDENCE/port-forward.log" 2>&1 &
  PF_PID=$!
  wait_for 30 curl -fsS http://localhost:5000/v2/
}

# publish <rev>: render the app at <rev> and push it as the artifact Flux follows.
publish() {
  rm -rf "$SRC" && mkdir -p "$SRC"
  cat >"$SRC/deployment.yaml" <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: $app_name, namespace: $ns}
spec:
  # No replicas field: Flagger owns the target's scale (Flagger docs).
  progressDeadlineSeconds: 60
  selector: {matchLabels: {app: $app_name}}
  template:
    metadata: {labels: {app: $app_name}}
    spec:
      terminationGracePeriodSeconds: 5
      containers:
        - name: podinfo
          image: $PODINFO_IMAGE
          env: [{name: PODINFO_UI_MESSAGE, value: "$1"}]
          ports: [{name: http, containerPort: 9898}]
          readinessProbe: {httpGet: {path: /readyz, port: http}, periodSeconds: 2}
          resources:
            requests: {cpu: 100m, memory: 32Mi}
            limits: {cpu: 100m, memory: 64Mi}
EOF
  flux push artifact "oci://localhost:5000/app:latest" --path="$SRC" --source=e2e --revision="$1" \
    >>"$EVIDENCE/flux-push.log" 2>&1
  log "published $1"
}

ks_field() { k -n flux-system get kustomization app -o jsonpath="$1"; }
ks_ready_is() { [ "$(ks_field '{.status.conditions[?(@.type=="Ready")].status}')" = "$1" ]; }
ks_message_has() { grep -q "$1" <<<"$(ks_field '{.status.conditions[?(@.type=="Ready")].message}')"; }
# The OCIRepository revision is "latest@sha256:...", so "applied" is read
# from the live target template instead.
target_is() { [ "$(k -n $ns get deploy $app_name -o jsonpath='{.spec.template.spec.containers[0].env[0].value}' 2>/dev/null)" = "$1" ]; }

scenario() {
  registry
  k create namespace $ns
  k label namespace $ns e2e.capacityops.io/mode=enforce
  k apply -f - <<EOF
apiVersion: v1
kind: ResourceQuota
metadata: {name: e2e, namespace: $ns}
spec:
  hard: {requests.cpu: "2", requests.memory: 4Gi, limits.cpu: "16", limits.memory: 8Gi, pods: "30"}
EOF
  publish v1
  k apply -f - <<EOF
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata: {name: app, namespace: flux-system}
spec:
  interval: 10s
  url: oci://registry.registry.svc.cluster.local:5000/app
  insecure: true
  ref: {tag: latest}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: app, namespace: flux-system}
spec:
  interval: 15s
  retryInterval: 10s
  timeout: 30s
  prune: false
  sourceRef: {kind: OCIRepository, name: app}
  path: ./
EOF
  wait_for 120 target_is v1
  k -n $ns rollout status deploy/$app_name --timeout=120s
  canary $ns $app_name 8
  wait_for 180 phase_is $ns $app_name Initialized
  snap $ns flux-initialized

  publish v2
  wait_for 120 target_is v2
  wait_for 120 phase_is $ns $app_name Progressing
  wait_for 60 rr_phase_is $ns "Approved|Deploying"
  check E02.0 "E02: Flux applied v2 and Flagger is analysing it under a reservation" rr_phase_is $ns "Approved|Deploying"

  publish v3
  wait_for 90 ks_message_has "CapacityOps revision lock"
  snap $ns flux-v3-refused
  check E02.1 "E02: Flux's apply of v3 is refused by the revision lock" ks_message_has "CapacityOps revision lock"
  check E02.2 "E02: the Kustomization reports Ready=False (Flux retries; nothing is lost)" ks_ready_is False
  check E02.3 "E02: the live target still runs v2" target_is v2
  wait_for 360 phase_is $ns $app_name Succeeded
  check E02.4 "E02: the active v2 completes while Flux retries v3" primary_is $ns $app_name v2
  local failures
  failures="$(k -n flux-system get events --field-selector involvedObject.name=app -o jsonpath='{range .items[*]}{.reason} {.count}{"\n"}{end}' | awk '$1 ~ /Fail/ {n += $2} END {print n + 0}')"
  log "Flux reconciliation failures while locked: $failures"
  echo "$failures" >"$EVIDENCE/flux-failures.txt"

  # E03: once v2 ends, Flux's next retry applies v3, which is gated normally.
  wait_for 180 target_is v3
  check E03.5 "E03: Flux applies v3 after the v2 release ends" target_is v3
  check E03.6 "E03: the Kustomization is Ready again" ks_ready_is True
  wait_for 120 phase_is $ns $app_name Progressing
  wait_for 360 phase_is $ns $app_name Succeeded
  snap $ns flux-v3-done
  check E03.7 "E03: Flagger promotes v3 through the gate" primary_is $ns $app_name v3
  wait_for 120 reservations_are e2e-enforce 0
  check E03.8 "E03: no reservation is left behind" reservations_are e2e-enforce 0
  check E03.9 "E03: one ReleaseRequest per delivered revision (v2, v3), both Completed" rr_phase_count_is $ns Completed 2
}

collect() {
  operator_logs >"$EVIDENCE/capacityops.log" 2>&1 || true
  k -n flagger-system logs deploy/flagger --tail=-1 >"$EVIDENCE/flagger.log" 2>&1 || true
  k -n flux-system logs deploy/kustomize-controller --tail=-1 >"$EVIDENCE/kustomize-controller.log" 2>&1 || true
  k -n flux-system get ocirepositories,kustomizations -o yaml >"$EVIDENCE/flux-objects.yaml" 2>&1 || true
  k -n flux-system get events --sort-by=.lastTimestamp >"$EVIDENCE/flux-events.txt" 2>&1 || true
  k get releaserequests -A -o wide >"$EVIDENCE/releaserequests.txt" 2>&1 || true
}

trap '[ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null || true' EXIT
scenario
collect
echo "failed checks: $FAILED"
[ "$FAILED" -eq 0 ]
