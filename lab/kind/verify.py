"""Check each Phase 1 finding against the data captured by the experiments.

A FAIL means the observed behaviour differs from what is documented in
docs/experiments/phase1/README.md; investigate it rather than forcing it.
"""
import json
import os
import sys

OUT = sys.argv[1] if len(sys.argv) > 1 else "out"


def rows(exp, name):
    with open(os.path.join(OUT, exp, name)) as f:
        result = []
        for line in f:
            try:
                result.append(json.loads(line))
            except ValueError:
                pass
        return result


def text(exp, name):
    with open(os.path.join(OUT, exp, name)) as f:
        return f.read()


def watch(exp, kind, **match):
    return [r for r in rows(exp, "watch.jsonl")
            if r["kind"] == kind and all(r.get(k) == v for k, v in match.items())]


def hooks(exp, hook):
    return [r for r in rows(exp, "hooks.jsonl") if r["hook"] == hook]


def phases(exp):
    return [r["phase"] for r in watch(exp, "Canary")]


def millis(q):
    return int(q[:-1]) if q.endswith("m") else int(float(q) * 1000)


def quota(exp):
    return [millis(r["used"]["requests.cpu"]) for r in watch(exp, "ResourceQuota") if "requests.cpu" in r["used"]]


def live_pods(exp, app):
    """Return (timestamp, {name: pod}) after every pod event for one app."""
    pods = {}
    for r in watch(exp, "Pod", app=app):
        if r["watch"] == "DELETED":
            pods.pop(r["name"], None)
        else:
            pods[r["name"]] = r
        yield r["t"], dict(pods)


def max_pods(exp, app):
    return max((len(p) for _, p in live_pods(exp, app)), default=0)


def final_pods(exp, app):
    last = {}
    for _, last in live_pods(exp, app):
        pass
    return [p for p in last.values() if not p["deleting"]]


def deploy(exp, name):
    return watch(exp, "Deployment", name=name)


def check_e01():
    gate, pre = hooks("e01-baseline", "confirm-rollout"), hooks("e01-baseline", "pre-rollout")
    yield "gate checksum differs from the checksum of the release it gates", \
        gate[0]["body"]["checksum"] != pre[0]["body"]["checksum"]
    yield "gate checksum of release 2 is release 1's checksum", \
        gate[1]["body"]["checksum"] == pre[0]["body"]["checksum"]
    yield "two releases reach Succeeded", phases("e01-baseline")[-1] == "Succeeded" and len(pre) == 2
    yield "promotion peak 600m exceeds Green+maxSurge estimate (500m)", max(quota("e01-baseline")) == 600


def check_e02():
    exp = "e02-partial-green"
    yield "Green wants 3, only 2 pods created", \
        max(d["spec"] for d in deploy(exp, "podinfo")) == 3 and max_pods(exp, "podinfo") == 2
    yield "FailedCreate: exceeded quota", \
        any("exceeded quota" in (e["message"] or "") for e in watch(exp, "Event", reason="FailedCreate"))
    yield "fails without running any analysis", "Failed" in phases(exp) and not hooks(exp, "rollout")
    yield "quota returns to 300m", quota(exp)[-1] == 300


def check_e03():
    ready = lambda exp: [d["ready"] for d in deploy(exp, "podinfo-primary")]
    yield "control: production scales to 4", ready("e03a-hpa-control")[-1] == 4
    exp = "e03b-hpa-one-slot"
    yield "one slot: production stuck at 3 of 4", \
        deploy(exp, "podinfo-primary")[-1]["spec"] == 4 and ready(exp)[-1] == 3
    yield "one slot: rollout frozen in Progressing", \
        phases(exp)[-1] == "Progressing" and watch(exp, "Canary")[-1]["iterations"] < 10
    exp = "e03c-hpa-no-slot"
    yield "no slot: Flagger fails the rollout", phases(exp)[-1] == "Failed"
    yield "no slot: production reaches 4 only after rollback", ready(exp)[-1] == 4


def check_e04():
    exp = "e04-gate"
    gate = hooks(exp, "confirm-rollout")
    refused = [g for g in gate if g["code"] == 403]
    yield "gate retried for more than 3x progressDeadline", refused[-1]["ts"] - refused[0]["ts"] > 180
    approved_at = next(g["ts"] for g in gate if g["code"] == 200)
    yield "Green stays at 0 while gated", \
        all(d["spec"] == 0 for d in deploy(exp, "podinfo") if d["t"] < approved_at)
    yield "checksum unchanged although revision changed while gated", \
        len({g["body"]["checksum"] for g in gate}) == 1
    yield "succeeds after quota restore and HTTP 200", phases(exp)[-1] == "Succeeded"


def check_e07():
    exp = "e07-midflight-revision"
    yield "confirm-rollout not called again for the new revision", len(hooks(exp, "confirm-rollout")) == 1
    yield "unapproved 300m Green pods are created", any(p["cpu"] == "300m" for p in watch(exp, "Pod", app="podinfo"))
    yield "promotion then stalls on quota", phases(exp)[-1] == "Promoting"


def check_e08():
    green = lambda exp: max(d["spec"] for d in deploy(exp, "podinfo"))
    yield "no HPA: Green = live production replicas (3)", green("e08a-no-hpa") == 3
    yield "HPA minReplicas=1: Green = 1 while production = 3", green("e08b-hpa-min1") == 1
    exp = "e08d-manifest-replicas"
    first_gate = hooks(exp, "confirm-rollout")[0]["ts"]
    yield "manifest with replicas creates Green pods before the gate is asked", \
        any(p["t"] < first_gate for p in watch(exp, "Pod", app="podinfo"))
    yield "and they stay while the gate refuses", len(final_pods(exp, "podinfo")) == 2


def check_e09():
    exp = "e09-rollback"
    yield "failed checks roll back to Failed", "Failed" in phases(exp)
    yield "quota returns to 200m", quota(exp)[-1] == 200
    failed = hooks(exp, "pre-rollout")[0]["body"]["checksum"]
    after = [g for g in hooks(exp, "confirm-rollout") if g["code"] == 403]
    yield "after a Failed release the gate checksum is not the previous one", after[0]["body"]["checksum"] != failed


def check_e10():
    for exp, label in (("e10b-no-surge-room-default", "default strategy"),
                       ("e10c-no-surge-room-maxunavailable0", "maxUnavailable=0")):
        yield f"{label}: promotion fails when only Green fits", phases(exp)[-1] == "Failed"
        yield f"{label}: Green keeps running after Failed", len(final_pods(exp, "podinfo")) > 0
    yield "maxSurge=100%: peak = baseline + Green + all new pods (600m)", max(quota("e10d-peak-maxsurge100")) == 600


def check_e11():
    exp = "e11-webhook-unavailable"
    yield "unreachable webhook holds the rollout with Green at 0", "green replicas=0" in text(exp, "steps.log")
    yield "resumes once reachable", phases(exp)[-1] == "Succeeded"


def check_e12():
    result = text("e12-node-vs-quota", "result.txt")
    yield "quota rejection is FailedCreate", "exceeded quota" in result
    yield "node shortage is a Pending pod with FailedScheduling", \
        "Pending" in result and "Insufficient cpu" in result


def check_e13():
    yield "target HPA grows Green from 1 to 4 during analysis", \
        max(d["spec"] for d in deploy("e13-green-hpa-growth", "podinfo")) == 4


def check_e14():
    exp = "e14a-rollback-hook"
    yield "rollback hook aborts an unapproved in-flight revision", "Failed" in phases(exp)
    yield "and Green is removed, quota back to 200m", deploy(exp, "podinfo")[-1]["spec"] == 0 and quota(exp)[-1] == 200
    exp = "e14b-confirm-promotion-hold"
    released = [h["ts"] for h in hooks(exp, "confirm-promotion") if h["code"] == 200][0]
    yield "refused confirm-promotion holds in WaitingPromotion", "WaitingPromotion" in phases(exp)
    yield "no new production pod is attempted while held", \
        not [p for p in watch(exp, "Pod", app="podinfo-primary") if p["revision"] == "rev-b" and p["t"] < released] \
        and not [e for e in watch(exp, "Event", reason="FailedCreate") if e["t"] < released]
    yield "succeeds once quota and approval allow", phases(exp)[-1] == "Succeeded"


def main():
    failures = total = 0
    for name, fn in sorted(globals().items()):
        if not name.startswith("check_"):
            continue
        try:
            for description, ok in fn():
                total += 1
                failures += not ok
                print(f"{'PASS' if ok else 'FAIL'}  {name[6:]}  {description}")
        except (OSError, IndexError, KeyError, StopIteration) as err:
            total += 1
            failures += 1
            print(f"FAIL  {name[6:]}  no usable data: {type(err).__name__}: {err}")
    print(f"\n{total - failures}/{total} findings reproduced")
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
