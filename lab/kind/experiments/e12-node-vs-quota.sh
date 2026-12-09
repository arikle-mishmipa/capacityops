#!/usr/bin/env bash
# E12: quota rejection (no Pod object) vs. insufficient node capacity (Pending Pod).
source "$(dirname "$0")/../lib.sh"
guard
trap - EXIT
out="$OUT_ROOT/e12-node-vs-quota"
rm -rf "$out"; mkdir -p "$out"
reset_namespace
k delete namespace lab-node --ignore-not-found --wait=true >/dev/null
k create namespace "$NS" >/dev/null
k create namespace lab-node >/dev/null
k apply -f "$LAB_DIR/manifests/quota.yaml" >/dev/null
set_quota 100m
REPLICAS=3 render app.yaml | k apply -f - >/dev/null
# Create with the oversized request in one step so there is a single revision.
k -n lab-node create deployment too-big --image="$PODINFO_IMAGE" --dry-run=client -o yaml |
  k set resources --local -f - --requests=cpu=64 -o yaml | k apply -f - >/dev/null
sleep 45
{
  echo "== node allocatable cpu: $(k get node -o jsonpath='{.items[0].status.allocatable.cpu}')"
  echo; echo "== A. namespace quota rejection (quota 100m, 3 replicas of 100m)"
  k -n "$NS" get deploy,rs,pods
  k -n "$NS" get events --field-selector reason=FailedCreate -o custom-columns=REASON:.reason,OBJECT:.involvedObject.kind,MESSAGE:.message
  echo; echo "== B. insufficient node capacity (no quota, one pod requesting 64 CPU)"
  k -n lab-node get deploy,rs,pods
  k -n lab-node get events --field-selector reason=FailedScheduling -o custom-columns=REASON:.reason,OBJECT:.involvedObject.kind,MESSAGE:.message
} | tee "$out/result.txt"
k delete namespace lab-node --wait=false >/dev/null
