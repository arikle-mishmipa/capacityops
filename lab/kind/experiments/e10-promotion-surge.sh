#!/usr/bin/env bash
# E10: promotion (production rolling update while Green still runs).
#   b: quota fits Green but no surge, default 25%/25% strategy
#   c: quota fits Green but no surge, maxUnavailable=0
#   d: generous quota, maxSurge=100% -> observed peak
source "$(dirname "$0")/../lib.sh"
guard

REPLICAS=4 ITERATIONS=2 CANARY_PD=60 DEPLOY_PD=90 setup_app
set_quota 800m
observe_start e10b-no-surge-room-default
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Succeeded|Failed" 300
hold 30
observe_stop

REPLICAS=2 ITERATIONS=2 CANARY_PD=60 DEPLOY_PD=90 MAX_SURGE=1 MAX_UNAVAILABLE=0 setup_app
set_quota 400m
observe_start e10c-no-surge-room-maxunavailable0
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Succeeded|Failed" 300
hold 60
observe_stop

REPLICAS=2 ITERATIONS=2 MAX_SURGE=100% MAX_UNAVAILABLE=0 setup_app
observe_start e10d-peak-maxsurge100
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Succeeded|Failed" 240
hold 20
