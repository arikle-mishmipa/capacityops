#!/usr/bin/env bash
# Lab safety guard. Pure checks (no cluster access): lib.sh gathers the facts and
# calls lab_guard_check; tests/guard_test.sh exercises it without any cluster.
#
# The lab may only ever talk to ONE cluster: the single-node Kind cluster
# "capacityops", through its own kubeconfig file. Every other cluster (other
# local Kind clusters, remote or company clusters, the e2e cluster) is refused.

LAB_GUARD_CLUSTER="capacityops"
LAB_GUARD_CONTEXT="kind-capacityops"
LAB_GUARD_NODE="capacityops-control-plane"

# lab_guard_name <cluster-name>: refuse any cluster name except the lab's.
# Used before kind create/delete, when there is no API server to ask yet.
lab_guard_name() {
  if [ "${1:-}" != "$LAB_GUARD_CLUSTER" ]; then
    echo "lab guard: cluster name '${1:-}' is not the lab cluster '$LAB_GUARD_CLUSTER'" >&2
    return 1
  fi
}

# lab_guard_check <cluster-name> <kubeconfig-path> <expected-kubeconfig-path>
#                 <contexts (space separated)> <current-context> <server> <node names (space separated)>
# Returns 0 only when every fact identifies the lab cluster.
lab_guard_check() {
  local name="$1" kubeconfig="$2" expected_kubeconfig="$3" contexts="$4" current="$5" server="$6" nodes="$7"
  local fail=0
  lab_guard_name "$name" || fail=1
  if [ -z "$kubeconfig" ] || [ "$kubeconfig" != "$expected_kubeconfig" ]; then
    echo "lab guard: kubeconfig '$kubeconfig' is not the lab kubeconfig '$expected_kubeconfig'" >&2; fail=1
  fi
  case "$kubeconfig" in
    */.kube/*) echo "lab guard: refusing a kubeconfig inside a .kube directory: '$kubeconfig'" >&2; fail=1 ;;
  esac
  if [ -n "${HOME:-}" ] && [ "$kubeconfig" = "$HOME/.kube/config" ]; then
    echo "lab guard: refusing the default kubeconfig" >&2; fail=1
  fi
  # shellcheck disable=SC2086
  set -- $contexts
  if [ "$#" -ne 1 ] || [ "$1" != "$LAB_GUARD_CONTEXT" ]; then
    echo "lab guard: lab kubeconfig must hold exactly one context '$LAB_GUARD_CONTEXT' (has: '$contexts')" >&2; fail=1
  fi
  if [ "$current" != "$LAB_GUARD_CONTEXT" ]; then
    echo "lab guard: current context '$current' is not '$LAB_GUARD_CONTEXT'" >&2; fail=1
  fi
  if ! [[ "$server" =~ ^https://127\.0\.0\.1:[0-9]+$ ]]; then
    echo "lab guard: API server '$server' is not a local Kind endpoint" >&2; fail=1
  fi
  # The API server must report exactly the lab's single node. Every Kind
  # cluster names its nodes after itself, so this identifies the cluster that
  # actually answered, even if the kubeconfig was edited to point elsewhere.
  # shellcheck disable=SC2086
  set -- $nodes
  if [ "$#" -ne 1 ] || [ "$1" != "$LAB_GUARD_NODE" ]; then
    echo "lab guard: API server reports nodes '$nodes', expected only '$LAB_GUARD_NODE'" >&2; fail=1
  fi
  return "$fail"
}
