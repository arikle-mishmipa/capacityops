#!/usr/bin/env bash
# E9: failed analysis -> rollback -> how long until quota is released? Then a
# further revision is gated to see which checksum follows a failed release.
source "$(dirname "$0")/../lib.sh"
guard
REPLICAS=2 ITERATIONS=5 setup_app
set_quota 1
hook rollout 500
observe_start e09-rollback
new_revision rev-b
wait_phase "Progressing" 60
wait_phase "Failed" 180
hold 30
hooks_reset
hook confirm-rollout 403
new_revision rev-c
wait_phase "Waiting" 60
hold 25
