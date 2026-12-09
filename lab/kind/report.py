"""Turn an experiment's watch stream and hook log into timeline.txt and summary.txt."""
import collections
import datetime
import json
import os
import sys


def load(path):
    rows = []
    if os.path.exists(path):
        with open(path) as f:
            for line in f:
                try:
                    rows.append(json.loads(line))
                except ValueError:
                    pass
    return rows


def millis(q):
    if q is None:
        return 0
    return int(q[:-1]) if q.endswith("m") else int(float(q) * 1000)


def main(out):
    items = [(r["t"], "watch", r) for r in load(os.path.join(out, "watch.jsonl"))]
    items += [(r["ts"], "hook", r) for r in load(os.path.join(out, "hooks.jsonl"))]
    if os.path.exists(os.path.join(out, "steps.log")):
        with open(os.path.join(out, "steps.log")) as f:
            for line in f:
                stamp, _, text = line.rstrip("\n").partition(" ")
                t = datetime.datetime.strptime(stamp, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc)
                items.append((t.timestamp(), "step", text))
    items.sort(key=lambda x: x[0])
    if not items:
        return
    start = items[0][0]
    lines, last, pods, seen_events = [], {}, {}, set()
    peak = collections.defaultdict(int)
    hooks = collections.Counter()

    def emit(t, key, text):
        if key is not None:
            if last.get(key) == text:
                return
            last[key] = text
        clock = datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%H:%M:%S")
        lines.append(f"{clock} T+{t - start:7.1f}  {text}")

    for t, source, r in items:
        if source == "step":
            emit(t, None, f"== {r}")
            continue
        if source == "hook":
            body = r.get("body") if isinstance(r.get("body"), dict) else {}
            hooks[(r["hook"], r["code"])] += 1
            if r["hook"] == "event":
                continue
            emit(t, None, f"HOOK   {r['hook']} -> {r['code']} phase={body.get('phase')} checksum={body.get('checksum')}")
            continue
        kind = r["kind"]
        if kind == "ResourceQuota":
            used, hard = r["used"], r["hard"]
            if "requests.cpu" not in used:
                continue
            peak["quota requests.cpu (m)"] = max(peak["quota requests.cpu (m)"], millis(used["requests.cpu"]))
            peak["quota pods"] = max(peak["quota pods"], int(used.get("pods", 0)))
            emit(t, "quota", f"QUOTA  used requests.cpu={used['requests.cpu']}/{hard['requests.cpu']} pods={used.get('pods')}")
        elif kind == "Deployment":
            cond = r["conditions"]
            emit(t, "d" + r["name"], f"DEPLOY {r['name']}: spec={r['spec']} replicas={r['replicas']} updated={r['updated']} "
                 f"ready={r['ready']} Available={cond.get('Available', '-')} Progressing={cond.get('Progressing', '-')}")
        elif kind == "Pod":
            if r["watch"] == "DELETED":
                pods.pop(r["name"], None)
            else:
                pods[r["name"]] = r
            groups = collections.defaultdict(collections.Counter)
            for p in pods.values():
                group = "podinfo-primary" if p["app"] == "podinfo-primary" else p["app"]
                state = "Terminating" if p["deleting"] else p["phase"]
                groups[group][f"{state}[{p['revision']},{p['cpu']}]"] += 1
            peak["pod objects"] = max(peak["pod objects"], len(pods))
            for group in ("podinfo", "podinfo-primary"):
                counts = groups.get(group, {})
                peak[f"{group} pod objects"] = max(peak[f"{group} pod objects"], sum(counts.values()))
                text = " ".join(f"{k}={v}" for k, v in sorted(counts.items())) or "none"
                emit(t, "p" + group, f"PODS   {group}: {text}")
        elif kind == "Canary":
            emit(t, "canary", f"CANARY phase={r['phase']} iterations={r['iterations']} failedChecks={r['failedChecks']} "
                 f"lastAppliedSpec={r['lastAppliedSpec']} lastPromotedSpec={r['lastPromotedSpec']}")
        elif kind == "HorizontalPodAutoscaler":
            emit(t, "h" + r["name"], f"HPA    {r['name']}: current={r['current']} desired={r['desired']} min={r['min']} max={r['max']}")
        elif kind == "Event":
            if r["reason"] in ("Pulled", "Created", "Started", "Killing", "Pulling", "Scheduled"):
                continue
            key = (r["object"].rsplit("-", 1)[0] if r["object"].startswith("Pod/") else r["object"], r["reason"],
                   (r["message"] or "")[:60])
            if key in seen_events:
                continue
            seen_events.add(key)
            emit(t, None, f"EVENT  {r['type']} {r['reason']} {r['object']}: {r['message']}")

    with open(os.path.join(out, "timeline.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")
    with open(os.path.join(out, "summary.txt"), "w") as f:
        f.write("peaks:\n" + "".join(f"  {k}: {v}\n" for k, v in sorted(peak.items())))
        f.write("hook calls (hook, http code): count\n" + "".join(f"  {h} {c}: {n}\n" for (h, c), n in sorted(hooks.items())))


if __name__ == "__main__":
    main(sys.argv[1])
