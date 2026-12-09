#!/usr/bin/env bash
# E11: what happens when the confirm-rollout endpoint is unreachable?
# (Relevant to CapacityOps audit mode.)
source "$(dirname "$0")/../lib.sh"
guard
restore() { k -n "$TOOLS_NS" patch svc hookrec -p '{"spec":{"selector":{"app":"hookrec"}}}' >/dev/null; }
trap 'restore; observe_stop' EXIT
REPLICAS=2 ITERATIONS=2 CANARY_PD=60 setup_app
observe_start e11-webhook-unavailable
k -n "$TOOLS_NS" patch svc hookrec -p '{"spec":{"selector":{"app":"nobody"}}}' >/dev/null
log "webhook service has no endpoints"
new_revision rev-b
wait_phase "Waiting" 90
hold 90
log "still unavailable: phase=$(canary_phase) green replicas=$(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}')"
restore
log "webhook service restored"
wait_phase "Progressing" 90
wait_phase "Succeeded|Failed" 180
