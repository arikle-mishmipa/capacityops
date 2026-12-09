#!/usr/bin/env bash
# Run every experiment in order (about 55 minutes), then verify the findings.
# Requires up.sh first. Raw results land in lab/kind/out/<experiment>/.
set -u
cd "$(dirname "$0")"
mkdir -p out
for script in experiments/e*.sh; do
  name="$(basename "$script" .sh)"
  echo "== $name"
  "$script" >"out/$name.run" 2>&1 || echo "   $name exited non-zero (see out/$name.run)"
done
python3 verify.py out
