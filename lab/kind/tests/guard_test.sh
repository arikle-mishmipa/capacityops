#!/usr/bin/env bash
# Tests for lab/kind/guard.sh. Needs no cluster, Docker or network.
#
# Extra cluster names to reject (for example, the other Kind clusters on a
# workstation, which are not published here) can be passed as:
#   LAB_GUARD_EXTRA_REJECT="name-a name-b" bash lab/kind/tests/guard_test.sh
set -uo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../guard.sh
source "$DIR/guard.sh"

pass=0
failures=0
KC="/work/capacityops/lab/kind/out/kubeconfig"
SERVER="https://127.0.0.1:50321"

expect() { # expect <accept|reject> <description> <args...>
  local want="$1" desc="$2"; shift 2
  if lab_guard_check "$@" 2>/dev/null; then got=accept; else got=reject; fi
  if [ "$got" = "$want" ]; then pass=$((pass + 1)); else
    failures=$((failures + 1)); echo "FAIL: $desc (want $want, got $got)"; fi
}
expect_name() { # expect_name <accept|reject> <name>
  if lab_guard_name "$2" 2>/dev/null; then got=accept; else got=reject; fi
  if [ "$got" = "$1" ]; then pass=$((pass + 1)); else
    failures=$((failures + 1)); echo "FAIL: name '$2' (want $1, got $got)"; fi
}

# The lab cluster itself.
expect accept "lab cluster" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"

# Other clusters, by every fact the guard checks.
reject_cluster() {
  local n="$1"
  expect_name reject "$n"
  expect reject "$n: cluster name" "$n" "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"
  expect reject "$n: context" capacityops "$KC" "$KC" "kind-$n" "kind-$n" "$SERVER" "capacityops-control-plane"
  expect reject "$n: extra context in lab kubeconfig" capacityops "$KC" "$KC" "kind-capacityops kind-$n" kind-capacityops "$SERVER" "capacityops-control-plane"
  expect reject "$n: API server reports its nodes" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "$n-control-plane"
  expect reject "$n: multi-node cluster" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "$n-control-plane $n-worker"
}
for n in kind capacityops-test-e2e capacityops-old platformops platform-app shared-observability other-cicd; do
  reject_cluster "$n"
done
for n in ${LAB_GUARD_EXTRA_REJECT:-}; do
  reject_cluster "$n"
done

expect_name reject ""
expect_name reject "capacityops "
expect_name reject "CAPACITYOPS"
expect_name accept capacityops

# Kubeconfig and endpoint checks.
expect reject "default kubeconfig" capacityops "$HOME/.kube/config" "$HOME/.kube/config" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"
expect reject "kubeconfig in a .kube directory" capacityops "/root/.kube/lab" "/root/.kube/lab" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"
expect reject "kubeconfig other than the lab file" capacityops "/tmp/other" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"
expect reject "empty kubeconfig path" capacityops "" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane"
expect reject "remote API server" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "https://10.1.2.3:443" "capacityops-control-plane"
expect reject "public API server" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "https://cluster.example.com" "capacityops-control-plane"
expect reject "lookalike endpoint" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "https://127.0.0.1.example.com:6443" "capacityops-control-plane"
expect reject "no current context" capacityops "$KC" "$KC" "kind-capacityops" "" "$SERVER" "capacityops-control-plane"
expect reject "API server unreachable (no nodes)" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" ""
expect reject "lab node plus a foreign node" capacityops "$KC" "$KC" "kind-capacityops" kind-capacityops "$SERVER" "capacityops-control-plane other-worker"

echo "lab guard tests: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
