"""Stream watch events for the lab namespace into one timestamped JSONL file."""
import argparse
import json
import signal
import subprocess
import sys
import threading
import time

RESOURCES = ["resourcequotas", "deployments.apps", "replicasets.apps", "pods",
             "canaries.flagger.app", "horizontalpodautoscalers.autoscaling", "events"]


def compact(o):
    kind, meta = o.get("kind"), o.get("metadata", {})
    spec, st = o.get("spec", {}), o.get("status", {})
    out = {"kind": kind, "name": meta.get("name")}
    if kind == "ResourceQuota":
        out.update(used=st.get("used", {}), hard=st.get("hard", {}))
    elif kind in ("Deployment", "ReplicaSet"):
        out.update(spec=spec.get("replicas"), replicas=st.get("replicas", 0),
                   updated=st.get("updatedReplicas", 0), ready=st.get("readyReplicas", 0),
                   available=st.get("availableReplicas", 0),
                   conditions={c["type"]: f'{c["status"]}/{c.get("reason", "")}' for c in st.get("conditions", [])})
        owners = meta.get("ownerReferences") or [{}]
        out["owner"] = owners[0].get("name")
    elif kind == "Pod":
        c = spec.get("containers", [{}])[0]
        env = {e["name"]: e.get("value") for e in c.get("env", [])}
        out.update(phase=st.get("phase"), deleting=bool(meta.get("deletionTimestamp")),
                   hash=meta.get("labels", {}).get("pod-template-hash"),
                   app=meta.get("labels", {}).get("app"),
                   cpu=c.get("resources", {}).get("requests", {}).get("cpu"),
                   revision=env.get("PODINFO_UI_MESSAGE"),
                   unschedulable=any(x.get("reason") == "Unschedulable" for x in st.get("conditions", [])))
    elif kind == "Canary":
        out.update({k: st.get(k) for k in ("phase", "iterations", "failedChecks", "lastAppliedSpec", "lastPromotedSpec")})
    elif kind == "HorizontalPodAutoscaler":
        out.update(current=st.get("currentReplicas"), desired=st.get("desiredReplicas"),
                   min=spec.get("minReplicas"), max=spec.get("maxReplicas"))
    elif kind == "Event":
        obj = o.get("involvedObject", {})
        out.update(type=o.get("type"), reason=o.get("reason"), message=o.get("message"),
                   object=f'{obj.get("kind")}/{obj.get("name")}', count=o.get("count"))
    return out


def stream(args, resource, sink, lock, procs):
    cmd = ["kubectl", "--kubeconfig", args.kubeconfig, "--context", args.context, "-n", args.namespace,
           "get", resource, "--watch", "--output-watch-events", "-o", "json"]
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    procs.append(proc)
    for line in proc.stdout:  # one compact JSON object per watch event
        try:
            event = json.loads(line)
        except ValueError:
            continue
        record = {"t": time.time(), "watch": event.get("type"), **compact(event.get("object", {}))}
        with lock:
            sink.write(json.dumps(record) + "\n")
            sink.flush()


def main():
    p = argparse.ArgumentParser()
    for a in ("kubeconfig", "context", "namespace", "out"):
        p.add_argument("--" + a, required=True)
    args = p.parse_args()
    lock, procs = threading.Lock(), []
    with open(args.out, "w") as sink:
        def stop(*_):
            for proc in procs:
                proc.terminate()
            sys.exit(0)

        signal.signal(signal.SIGTERM, stop)
        for r in RESOURCES:
            threading.Thread(target=stream, args=(args, r, sink, lock, procs), daemon=True).start()
        while True:
            time.sleep(1)


if __name__ == "__main__":
    main()
