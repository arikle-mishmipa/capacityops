"""E01 race check: no template write is admitted after the gate's first 200.

Usage: race_report.py <writes.tsv> <operator.log> <namespace> <canary>

writes.tsv holds "<sent>\t<returned>\t<admitted|refused>\t<value>" lines
(RFC3339, ms) from the writer loop. operator.log is the CapacityOps log (JSON
lines, optionally prefixed by "[pod/...] ").

A write is admitted somewhere between the time it was sent and the time
kubectl returned, so only the send time bounds it. Exit 0 when no admitted
write was sent after the first confirm-rollout 200 for the canary that follows
the first write. Admitted writes still in flight at that 200 are listed as
in-flight: the client clock cannot order them, and the run checks them by
identity instead (E01.7: Flagger promoted exactly the last admitted revision,
which the gate took from the live target before it answered).
"""
import json
import sys
from datetime import datetime


def ts(value):
    if isinstance(value, (int, float)):
        return float(value)
    v = value.replace("Z", "+00:00")
    # Python < 3.11 cannot parse nanoseconds: keep microseconds.
    if "." in v:
        head, rest = v.split(".", 1)
        frac = "".join(c for c in rest if c.isdigit())
        tz = rest[len(frac):]
        v = f"{head}.{frac[:6]}{tz}"
    return datetime.fromisoformat(v).timestamp()


def main():
    writes_path, log_path, ns, canary = sys.argv[1:5]
    writes = []
    with open(writes_path) as f:
        for line in f:
            parts = line.rstrip("\n").split("\t")
            if len(parts) == 4:
                writes.append((ts(parts[0]), ts(parts[1]), parts[2], parts[3]))
    if not writes:
        print("no writes recorded")
        return 1
    start = writes[0][0]
    approvals = []
    with open(log_path) as f:
        for line in f:
            brace = line.find("{")
            if brace < 0:
                continue
            try:
                rec = json.loads(line[brace:])
            except ValueError:
                continue
            if (rec.get("msg") == "Gate answered" and rec.get("hook") == "confirm-rollout"
                    and rec.get("namespace") == ns and rec.get("canary") == canary
                    and rec.get("status") == 200 and "ts" in rec):
                t = ts(rec["ts"])
                if t >= start:
                    approvals.append(t)
    if not approvals:
        print("no confirm-rollout 200 after the first write")
        return 1
    first = min(approvals)
    admitted = [w for w in writes if w[2] == "admitted"]
    late = [w for w in admitted if w[0] > first]
    in_flight = [w for w in admitted if w[0] <= first < w[1]]
    print(f"writes={len(writes)} admitted={len(admitted)} first_200_after_start={first - start:.3f}s "
          f"late_admitted={len(late)} in_flight_admitted={len(in_flight)}")
    for w in in_flight:
        print(f"IN-FLIGHT {w[3]} sent={w[0] - first:+.3f}s returned={w[1] - first:+.3f}s")
    for w in late:
        print(f"LATE {w[3]} sent={w[0] - first:+.3f}s")
    return 1 if late else 0


if __name__ == "__main__":
    sys.exit(main())
