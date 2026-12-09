#!/usr/bin/env bash
# E7: a bigger revision is pushed while the rollout is Progressing and the gate
# would now refuse it. Is confirm-rollout called again?
source "$(dirname "$0")/../lib.sh"
guard
REPLICAS=2 ITERATIONS=9 CANARY_PD=60 setup_app
set_quota 1
observe_start e07-midflight-revision
new_revision rev-b
wait_phase "Progressing" 60
k -n "$NS" rollout status deploy/podinfo --timeout=90s >/dev/null
hold 20
hook confirm-rollout 403
k -n "$NS" patch deploy podinfo --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"podinfo","env":[{"name":"PODINFO_UI_MESSAGE","value":"rev-c-large"}],"resources":{"requests":{"cpu":"300m"},"limits":{"cpu":"300m"}}}]}}}}' >/dev/null
log "applied larger revision rev-c-large (300m) during Progressing; gate returns 403"
# Expected outcome: promotion starts, then stalls because the larger primary pod
# does not fit. It would only end at the Deployment progress deadline (600s).
wait_phase "Promoting" 240
hold 90
log "phase=$(canary_phase) quota used=$(quota_used_cpu)"
