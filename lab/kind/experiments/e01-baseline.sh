#!/usr/bin/env bash
# E1 (+E7 checksum, E10a peak): two successful rollouts with sufficient quota.
source "$(dirname "$0")/../lib.sh"
guard
REPLICAS=2 ITERATIONS=3 setup_app
set_quota 1
observe_start e01-baseline
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Succeeded" 180
hold 20
new_revision rev-c
wait_phase "Progressing" 60
wait_phase "Succeeded" 180
hold 20
