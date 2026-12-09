#!/usr/bin/env bash
# E8: how many Green replicas does Flagger create?
#   a: no HPA, production manually scaled     b: HPA min below current production
#   d: manifest that still sets spec.replicas while the gate refuses
# (HPA minReplicas=2 is covered by E3.)
source "$(dirname "$0")/../lib.sh"
guard
green() { k -n "$NS" get deploy podinfo -o jsonpath='{.spec.replicas}'; }
primary() { k -n "$NS" get deploy podinfo-primary -o jsonpath='{.spec.replicas}'; }

REPLICAS=2 ITERATIONS=2 setup_app
k -n "$NS" scale deploy/podinfo-primary --replicas=3 >/dev/null
k -n "$NS" rollout status deploy/podinfo-primary --timeout=90s >/dev/null
observe_start e08a-no-hpa
log "before rollout: target manifest replicas=2, live target=$(green), production=$(primary)"
new_revision rev-b
wait_phase "Progressing" 60
log "green replicas after approval: $(green)"
wait_phase "Succeeded" 180
log "production replicas after promotion: $(primary)"
observe_stop

HPA=1 HPA_MIN=1 PRIMARY_MIN=3 HPA_MAX=4 REPLICAS=2 ITERATIONS=2 setup_app
k -n "$NS" wait --for=jsonpath='{.status.readyReplicas}'=3 deploy/podinfo-primary --timeout=120s >/dev/null
observe_start e08b-hpa-min1
log "before rollout: green HPA min=1, production HPA min=3, production=$(primary)"
new_revision rev-b
wait_phase "Progressing" 60
log "green replicas after approval: $(green)"
wait_phase "Succeeded" 180
log "production replicas after promotion: $(primary)"
observe_stop

REPLICAS=2 ITERATIONS=2 setup_app
hook confirm-rollout 403
observe_start e08d-manifest-replicas
REPLICAS=2 REVISION=rev-b render app.yaml | k apply -f - >/dev/null
log "kubectl apply of full manifest (replicas: 2, rev-b) while gate returns 403"
wait_phase "Waiting" 60
hold 40
log "while Waiting: green spec.replicas=$(green) ready=$(k -n "$NS" get deploy podinfo -o jsonpath='{.status.readyReplicas}') quota used=$(quota_used_cpu)"
