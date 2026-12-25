"""Runs real boxes, the sensor and the Strands Fleet UI on a kind cluster that stays."""

import argparse
import json
import subprocess
import time

from prove import ROOT
from prove_hub import api, start_hub
from prove_k8s import ENVIRONMENT, KUBECONFIG, box_pod, kubectl, up

BOXES = {
    "docs-writer": ("Docs", "claude-code"),
    "triage-bot": ("Support", "strands"),
    "code-review": ("Platform", "claude-code"),
    "release-notes": ("Docs", "codex"),
    "invoice-bot": ("Finance", "custom"),
}
SILENT = "invoice-bot"
LATE = "triage-bot"
HOSTS = (ROOT / "fixture/box/demo-hosts.txt").read_text().split()


def deployment(name, address):
    team, agent = BOXES[name]
    pod = box_pod(name, address)
    spec, labels = pod["spec"], {**pod["metadata"]["labels"], "app": name}
    box = spec["containers"][0]
    spec["restartPolicy"] = "Always"
    spec["terminationGracePeriodSeconds"] = 5
    spec["hostAliases"][0]["hostnames"] = HOSTS
    spec["volumes"] = [{"name": "box", "emptyDir": {}}]
    box["volumeMounts"] = [{"name": "box", "mountPath": "/box"}]
    box["command"] = ["/opt/box/box", "run", "--config", "/box/box.toml"]
    spec["initContainers"] = [{
        "name": "policy", "image": box["image"], "imagePullPolicy": "Never",
        "command": ["python3", "/fixture/demo-setup.py"], "volumeMounts": box["volumeMounts"],
        "env": [{"name": k, "value": v} for k, v in (("NAME", name), ("TEAM", team), ("AGENT", agent), ("SILENT", str(name == SILENT)))],
        "securityContext": {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}},
    }]  # fmt: skip
    return {
        "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": name, "namespace": "boxes"},
        "spec": {
            "strategy": {"type": "Recreate"}, "selector": {"matchLabels": {"app": name}},
            "template": {"metadata": {"labels": labels}, "spec": spec},
        },
    }  # fmt: skip


def start(names, address):
    boxes = {"apiVersion": "v1", "kind": "List", "items": [deployment(name, address) for name in names]}
    kubectl("apply", "-f", "-", input=json.dumps(boxes))
    kubectl("-n", "boxes", "wait", "--for=condition=Available", "deploy", "--all", "--timeout=90s")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--hub", default=str(ROOT.parent / "strands-fleet-sensor/hub"), help="source of the Go hub")
    parser.add_argument("--port", default="5190")
    options = parser.parse_args()
    subprocess.run(["make", "-s", "-C", options.hub, "ui"], check=True, stdout=subprocess.DEVNULL)
    address = up()
    # The init container of these pods is not a box.
    policy = json.loads(kubectl("-n", "boxes", "get", "tracingpolicynamespaced", "box-connections", "-o", "json"))
    policy["spec"]["containerSelector"] = {"matchLabels": {"name": "box"}}
    kubectl("replace", "-f", "-", input=json.dumps(policy))
    start_hub(options.hub, "k8s/demo-hub.yaml", "ui")
    # The late box starts before a block, so it still permits what the newest policy forbids.
    start([LATE], address)
    deadline = time.time() + 60
    while not any(run.get("policy") for run in api("/api/fleet")["runs"]):
        if time.time() > deadline:
            raise SystemExit(f"{LATE} did not report its policy to the hub.")
        time.sleep(1)
    api("/api/block", {"hosts": ["slack.com"]})
    start([name for name in BOXES if name != LATE], address)
    print(f"Fleet UI: http://127.0.0.1:{options.port}/\nCluster:  export KUBECONFIG={KUBECONFIG}", flush=True)
    subprocess.run(["kubectl", "-n", "boxes", "port-forward", "pod/hub", f"{options.port}:4319"], env=ENVIRONMENT)


if __name__ == "__main__":
    main()
