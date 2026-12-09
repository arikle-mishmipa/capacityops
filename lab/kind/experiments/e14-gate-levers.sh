#!/usr/bin/env bash
# E14: can the other hooks close the gaps found in E7 and E10?
#   a: rollback hook returning 200 while an unapproved revision is in flight
#   b: confirm-promotion refusing (403) while the surge would not fit, then 200
source "$(dirname "$0")/../lib.sh"
guard

REPLICAS=2 ITERATIONS=30 setup_app
set_quota 1
observe_start e14a-rollback-hook
new_revision rev-b
wait_phase "Progressing" 60
k -n "$NS" rollout status deploy/podinfo --timeout=90s >/dev/null
new_revision rev-c
hold 15
hook rollback 200
wait_phase "Failed" 60
hold 20
log "after abort: green replicas=$(k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}') quota used=$(quota_used_cpu)"
observe_stop

REPLICAS=2 ITERATIONS=2 DEPLOY_PD=60 MAX_SURGE=1 MAX_UNAVAILABLE=0 setup_app
set_quota 400m
hook confirm-promotion 403
observe_start e14b-confirm-promotion-hold
new_revision rev-b
wait_phase "WaitingPromotion" 120
hold 100
log "held: phase=$(canary_phase) production updated=$(k -n "$NS" get deploy podinfo-primary -o jsonpath='{.status.updatedReplicas}') quota used=$(quota_used_cpu)"
set_quota 1
hook confirm-promotion 200
wait_phase "Succeeded|Failed" 180
