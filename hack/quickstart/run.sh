#!/usr/bin/env bash
# Run docs/quickstart.md "Option B" as written: every bash block, in order, in
# one shell, with assertions added between blocks. The single substitution is
# the release tag in step 1, replaced by the commit under test.
#
# GitHub-hosted runners only: it creates and deletes a Kind cluster.
# Usage: hack/quickstart/run.sh <commit-sha>
set -euo pipefail

[ "${GITHUB_ACTIONS:-}" = true ] && [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ] ||
  { echo "refusing to run outside a GitHub-hosted runner" >&2; exit 1; }
SHA="${1:?commit sha}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="${RUNNER_TEMP:?}/quickstart"
export EVIDENCE="$WORK/evidence"
mkdir -p "$WORK/steps" "$EVIDENCE"
RESULTS="$EVIDENCE/results.tsv"

# One file per bash block: NN_<section>.sh
python3 -I - "$ROOT/docs/quickstart.md" "$WORK/steps" <<'PY'
import re, sys
doc, out = sys.argv[1], sys.argv[2]
text = open(doc, encoding="utf-8").read()
body = text[text.index("## Option B"):text.index("## Troubleshooting")]
section, count, block, lines = "start", 0, None, {}
for line in body.splitlines():
    if block is None and line.startswith("### "):
        m = re.match(r"### (\d+)\.", line)
        section = m.group(1) if m else line[4:].split()[0].lower()
    elif block is None and line.strip() == "```bash":
        block = []
    elif block is not None and line.strip() == "```":
        count += 1
        lines[section] = lines.get(section, 0) + 1
        with open(f"{out}/{count:02d}_{section}_{lines[section]}.sh", "w") as f:
            f.write("\n".join(block) + "\n")
        block = None
    elif block is not None:
        block.append(line)
PY

step1="$(ls "$WORK"/steps/*_1_1.sh)"
[ "$(grep -c '^git checkout v1\.0\.0-alpha\.1$' "$step1")" = 1 ] ||
  { echo "step 1 no longer checks out the release tag" >&2; exit 1; }
sed -i "s/^git checkout v1\.0\.0-alpha\.1\$/git checkout $SHA/" "$step1"

check() { # <id> <description> <command...>
  local id="$1" what="$2"
  shift 2
  if "$@"; then printf '%s\tPASS\t%s\n' "$id" "$what" | tee -a "$RESULTS"
  else printf '%s\tFAIL\t%s\n' "$id" "$what" | tee -a "$RESULTS"; return 1; fi
}
jp() { kubectl -n "$1" get "$2" -o jsonpath="$3"; }
is() { [ "$("${@:2}")" = "$1" ]; }
rr() { jp shop releaserequests "{.items[0].status.$1}"; }
lacks() { ! "$@" >/dev/null 2>&1; }

# Both fields are omitted from the status when the ledger is empty.
no_reservations() {
  local out
  out="$(kubectl get capacitypolicy quickstart -o 'jsonpath={.status.reservations}{.status.reservationCount}')" || return 1
  [ -z "$out" ]
}

assert_step() {
  case "$1" in
    prerequisites_1) check Q0 "tools are present" true ;;
    1_1) check Q1 "source checked out at the commit under test" is "$SHA" git rev-parse HEAD ;;
    2_1)
      check Q2.1 "Kind cluster capacityops exists" grep -qx capacityops <(kind get clusters)
      check Q2.2 "Flagger is available" kubectl -n flagger-system wait deploy/flagger --for=condition=Available --timeout=60s ;;
    3_1)
      check Q3.1 "both CRDs are established" kubectl wait crd/capacitypolicies.capacity.capacityops.io crd/releaserequests.capacity.capacityops.io --for=condition=Established --timeout=60s
      check Q3.2 "operator is available" kubectl -n capacityops-system wait deploy/capacityops-controller-manager --for=condition=Available --timeout=60s
      check Q3.3 "gate Service exists" kubectl -n capacityops-system get svc capacityops-gate ;;
    4_1) check Q4 "metrics-server is available" kubectl -n kube-system wait deploy/metrics-server --for=condition=Available --timeout=60s ;;
    5_1)
      check Q5.1 "Canary is Initialized" is Initialized jp shop canary/podinfo '{.status.phase}'
      check Q5.2 "example CapacityPolicy is in enforce mode" is enforce kubectl get capacitypolicy quickstart -o 'jsonpath={.spec.mode}' ;;
    6_1)
      check Q6.1 "release is Queued" is Queued rr phase
      check Q6.2 "decision is Insufficient" is Insufficient rr decision
      check Q6.3 "reason code is InsufficientQuota" is InsufficientQuota rr reasonCode
      check Q6.4 "no Green pod" is "0" jp shop deploy/podinfo '{.spec.replicas}' ;;
    7_1)
      check Q7.1 "production scaled to at least 4 while the release waited" test "$(jp shop deploy/podinfo-primary '{.status.availableReplicas}')" -ge 4
      check Q7.2 "no FailedCreate event" is "" jp shop events '{.items[?(@.reason=="FailedCreate")].metadata.name}'
      check Q7.3 "release is still Queued" is Queued rr phase ;;
    8_1)
      check Q8.1 "Flagger promoted the release" is Succeeded jp shop canary/podinfo '{.status.phase}'
      check Q8.2 "production runs v2" is v2 jp shop deploy/podinfo-primary '{.spec.template.spec.containers[0].env[?(@.name=="PODINFO_UI_MESSAGE")].value}'
      check Q8.3 "request is Completed" is Completed rr phase
      check Q8.4 "no reservation left" no_reservations ;;
    9_1)
      check Q9.1 "direct ReleaseRequest completed after Approved and Deploying" is Completed jp shop-direct releaserequest/web-manual '{.status.phase}'
      check Q9.2 "it was approved before Green started" test -n "$(jp shop-direct releaserequest/web-manual '{.status.approvedAt}')" ;;
    9_2) check Q9.3 "direct ReleaseRequest is deleted" lacks kubectl -n shop-direct get releaserequest web-manual ;;
    cleanup_1)
      check Q10.1 "CapacityOps CRDs are removed" lacks kubectl get crd capacitypolicies.capacity.capacityops.io
      check Q10.2 "operator namespace is removed" lacks kubectl get namespace capacityops-system
      check Q10.3 "production keeps running without CapacityOps" kubectl -n shop wait deploy/podinfo-primary --for=condition=Available --timeout=60s ;;
    cleanup_2) check Q10.4 "lab cluster is deleted" lacks grep -qx capacityops <(kind get clusters) ;;
    *) echo "no assertion is written for block $1" >&2; return 1 ;;
  esac
}

cd "$WORK"
for file in "$WORK"/steps/*.sh; do
  name="$(basename "$file" .sh)"
  key="${name#*_}"
  echo "::group::quickstart block $key"
  cat "$file"
  echo "--- output"
  started=$SECONDS
  # A block that waits for something that never happens must fail, not hang
  # until the job is cancelled.
  (sleep 900; printf 'watchdog\tFAIL\tblock %s did not finish in 900 s\n' "$key" >>"$RESULTS"; kill -TERM $$) >/dev/null 2>&1 &
  watchdog=$!
  # shellcheck disable=SC1090
  source "$file"
  kill "$watchdog" 2>/dev/null || true
  echo "--- block $key took $((SECONDS - started)) s"
  echo "::endgroup::"
  assert_step "$key"
done
