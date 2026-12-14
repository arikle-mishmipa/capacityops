"""Summarise the HPA experiment (tests/kind/hpa.sh).

--starved <samples.csv>: exit 0 if production was below its HPA's desired count for >= 20 s.
--reached <samples.csv>: exit 0 if production reached the replicas its HPA
asked for (max available >= max desired), else 1.
--summary <dir>: print a Markdown comparison of case A (hpa-a) and B (hpa-b).
"""
import csv
import glob
import json
import os
import re
import sys


def samples(path):
    with open(path, newline="") as f:
        return list(csv.DictReader(f))


def num(v):
    try:
        return int(v)
    except (TypeError, ValueError):
        return 0


def reached(path):
    rows = samples(path)
    desired = max((num(r["hpa_desired"]) for r in rows), default=0)
    available = max((num(r["prod_available"]) for r in rows), default=0)
    return desired > 2 and available >= desired


def fortio_runs(directory, ns):
    runs = []
    for path in sorted(glob.glob(os.path.join(directory, ns + "-fortio-*.log"))):
        with open(path) as handle:
            # `kubectl logs` interleaves fortio's stderr note with the JSON on
            # stdout, sometimes in the middle of the document.
            text = re.sub(r"Successfully wrote \d+ bytes of Json data to stdout\n", "", handle.read())
        start = text.find("{")
        if start < 0:
            sys.exit(f"{path}: no JSON result")
        try:
            data, _ = json.JSONDecoder().raw_decode(text[start:])
        except ValueError as error:
            sys.exit(f"{path}: unreadable result, refusing to summarize without it: {error}")
        runs.append(data)
    return runs


def http_stats(runs):
    total = sum(r["DurationHistogram"]["Count"] for r in runs)
    ok = sum(int(n) for r in runs for code, n in r.get("RetCodes", {}).items() if code == "200")
    pct = {}
    for p in (50, 90, 99):
        vals = [x["Value"] for r in runs for x in r["DurationHistogram"].get("Percentiles", []) if x["Percentile"] == p]
        pct[p] = max(vals) * 1000 if vals else None
    qps = [r.get("ActualQPS", 0) for r in runs]
    return {"total": total, "errors": total - ok, "error_pct": 100.0 * (total - ok) / total if total else None,
            "p50": pct[50], "p90": pct[90], "p99": pct[99], "qps": sum(qps) / len(qps) if qps else None}


def seconds_below(rows):
    """Seconds (5 s samples) in which production had fewer available pods than its HPA asked for."""
    return 5 * sum(1 for r in rows if num(r["hpa_desired"]) > num(r["prod_available"]))


def phases(rows):
    seen, out = set(), []
    for r in rows:
        p = r.get("request_phase", "")
        if p and p not in seen:
            seen.add(p)
            out.append(f"{p} {r['time'][11:19]}")
    return " → ".join(out) or "—"


def summary(directory):
    cases = {"A: Flagger alone": "hpa-a", "B: Flagger + CapacityOps": "hpa-b"}
    data = {}
    for label, ns in cases.items():
        path = os.path.join(directory, ns + "-samples.csv")
        if not os.path.exists(path):
            continue
        rows = samples(path)
        dur = open(os.path.join(directory, ns + "-rollout-seconds")).read().split() \
            if os.path.exists(os.path.join(directory, ns + "-rollout-seconds")) else []
        data[label] = (rows, http_stats(fortio_runs(directory, ns)), dur)

    def fmt(v, suffix=""):
        if v is None:
            return "—"
        return f"{v:.1f}{suffix}" if isinstance(v, float) else f"{v}{suffix}"

    metrics = [
        ("Production HPA desired replicas (max)", lambda r, h, d: max(num(x["hpa_desired"]) for x in r)),
        ("Production available replicas (max)", lambda r, h, d: max(num(x["prod_available"]) for x in r)),
        ("Seconds with production below its HPA's desired count", lambda r, h, d: seconds_below(r)),
        ("Green replicas (max)", lambda r, h, d: max(num(x["green_spec"]) for x in r)),
        ("HPA CPU utilization (max %)", lambda r, h, d: max(num(x["cpu_util"]) for x in r)),
        ("FailedCreate events (quota rejections)", lambda r, h, d: num(r[-1]["failed_create_events"])),
        ("Quota requests.cpu used (last sample)", lambda r, h, d: r[-1]["quota_cpu_used"]),
        ("HTTP requests", lambda r, h, d: h["total"]),
        ("HTTP errors (non-200 or failed)", lambda r, h, d: h["errors"]),
        ("HTTP error rate", lambda r, h, d: fmt(h["error_pct"], " %")),
        ("Latency p50 (worst 30 s segment)", lambda r, h, d: fmt(h["p50"], " ms")),
        ("Latency p90 (worst 30 s segment)", lambda r, h, d: fmt(h["p90"], " ms")),
        ("Latency p99 (worst 30 s segment)", lambda r, h, d: fmt(h["p99"], " ms")),
        ("Achieved QPS (mean of segments)", lambda r, h, d: fmt(h["qps"])),
        ("Rollout duration from release (s)", lambda r, h, d: d[0] if d else "—"),
        ("Rollout duration after the quota raise (s)", lambda r, h, d: d[1] if len(d) > 1 else "n/a"),
        ("ReleaseRequest phases (first seen, UTC)", lambda r, h, d: phases(r)),
    ]
    labels = list(data)
    print("| Measurement | " + " | ".join(labels) + " |")
    print("|---|" + "---|" * len(labels))
    for name, fn in metrics:
        print(f"| {name} | " + " | ".join(str(fn(*data[x])) for x in labels) + " |")


if __name__ == "__main__":
    if sys.argv[1] == "--reached":
        sys.exit(0 if reached(sys.argv[2]) else 1)
    if sys.argv[1] == "--starved":
        sys.exit(0 if seconds_below(samples(sys.argv[2])) >= 20 else 1)
    if sys.argv[1] == "--summary":
        summary(sys.argv[2])
