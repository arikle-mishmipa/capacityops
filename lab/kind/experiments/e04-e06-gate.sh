#!/usr/bin/env bash
# E4/E5/E6/E7: gate returns 403 for 4x the progress deadline (revision changes
# while gated), then quota is restored and the gate returns 200.
source "$(dirname "$0")/../lib.sh"
guard
REPLICAS=3 ITERATIONS=3 CANARY_PD=60 setup_app
set_quota 500m
hook confirm-rollout 403
observe_start e04-gate
new_revision rev-b
wait_phase "Waiting" 60
hold 120
new_revision rev-c
hold 120
log "canary target replicas while gated: $(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}')"
set_quota 1
hook confirm-rollout 200
wait_phase "Progressing" 60
wait_phase "Succeeded|Failed" 240
hold 15
