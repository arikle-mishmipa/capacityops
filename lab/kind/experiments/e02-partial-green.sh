#!/usr/bin/env bash
# E2 (+E9 cleanup): quota fits production plus only part of Green. Flagger alone.
source "$(dirname "$0")/../lib.sh"
guard
REPLICAS=3 ITERATIONS=3 CANARY_PD=60 setup_app
set_quota 500m
observe_start e02-partial-green
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Failed|Succeeded" 240
hold 45
