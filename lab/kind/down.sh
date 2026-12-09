#!/usr/bin/env bash
# Delete only the lab cluster and the lab's local state.
source "$(dirname "$0")/lib.sh"
trap - EXIT
kind delete cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG"
rm -rf "$OUT_ROOT"
