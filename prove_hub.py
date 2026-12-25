"""Sends live records of Box and the sensor to a Strands Fleet hub, and checks what the hub finds."""

import argparse
import concurrent.futures
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import time

from prove import IMAGE, OUT, ROOT, docker
from prove_k8s import CLUSTER, NODE, call, kubectl, run_pod, up

HUB_IMAGE = "box-sensor-hub"
DIRECT, SILENT = "/opt/fixture/direct-client", "silent"


def start_hub(source, manifest="k8s/hub.yaml", tags=""):
    with tempfile.TemporaryDirectory() as folder:
        subprocess.run(
            ["go", "build", "-tags", tags, "-o", f"{folder}/hub", "."], cwd=source, check=True,
            env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "arm64"},
        )  # fmt: skip
        (pathlib.Path(folder) / "Dockerfile").write_text(f"FROM {IMAGE}\nCOPY hub base.dw /\n")
        shutil.copy(pathlib.Path(source) / "base.dw", folder)
        docker("build", "-q", "-t", HUB_IMAGE, folder)
    archive = subprocess.Popen(["docker", "save", f"{HUB_IMAGE}:latest"], stdout=subprocess.PIPE)
    call("docker", "exec", "-i", NODE, "ctr", "-n", "k8s.io", "images", "import", "-", stdin=archive.stdout)
    kubectl("apply", "-f", str(ROOT / manifest))
    kubectl("-n", "boxes", "wait", "--for=condition=Ready", "pod/hub", "--timeout=60s")
    kubectl("-n", "box-sensor", "set", "env", "ds/box-sensor", "HUB_URL=http://hub.boxes:4318")
    kubectl("-n", "box-sensor", "rollout", "status", "ds/box-sensor", "--timeout=60s")


def api(path, body=None):
    data = ["-H", "content-type: application/json", "-d", json.dumps(body)] if body else []
    return json.loads(kubectl("-n", "boxes", "exec", "hub", "--", "curl", "-sf", *data, f"http://127.0.0.1:4319{path}"))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--hub", default=str(ROOT.parent / "strands-fleet-sensor/hub"), help="source of the Go hub")
    parser.add_argument("--boxes", type=int, default=2)
    parser.add_argument("--keep", action="store_true", help="leave the cluster running")
    options = parser.parse_args()
    names = [f"box-{n}" for n in range(options.boxes)]
    try:
        address = up()
        start_hub(options.hub)
        with concurrent.futures.ThreadPoolExecutor() as pool:
            jobs = [pool.submit(run_pod, name, address, "box-hub") for name in names]
            jobs.append(pool.submit(run_pod, SILENT, address, "box-lost"))
            time.sleep(8)
            blocked_at = api("/api/block", {"hosts": ["server.test"]})["createdAt"]
            pods = {job.result()[0]["metadata"]["name"]: job.result()[0] for job in jobs}
        time.sleep(20)
        fleet = api("/api/fleet")
        log = [json.loads(line) for line in kubectl("-n", "boxes", "logs", "server", "--tail=-1").splitlines()]
        sensor_log = kubectl("-n", "box-sensor", "logs", "ds/box-sensor", "--tail=-1")
    finally:
        if not options.keep:
            call("kind", "delete", "cluster", "--name", CLUSTER)
    OUT.mkdir(exist_ok=True)
    (OUT / "fleet.json").write_text(json.dumps(fleet, indent=1))
    (OUT / "server.json").write_text(json.dumps(log))
    print(sensor_log[-600:])

    requests = lambda name: [  # noqa: E731
        e for e in log if e["event"] == "request" and e["client"].startswith(pods[name]["status"]["podIP"] + ":")
    ]
    findings = lambda name: {  # noqa: E731
        (f["kind"], f["binary"], f.get("host"), f["declared"], f["count"])
        for f in fleet["findings"] if f["network"]["pod"] == name
    }  # fmt: skip
    box_of = {run.get("network", {}).get("pod"): run["boxName"] for run in fleet["runs"]}
    passed = True

    def check(text, got, want):
        nonlocal passed
        passed &= got == want
        print(f"{'ok  ' if got == want else 'FAIL'} {text}: {got}" + ("" if got == want else f", expected {want}"))

    check("runs in the hub", len(fleet["runs"]), len(names))
    for name in names:
        late = sum(e["at"] / 1e6 > blocked_at for e in requests(name))
        check(f"{name}: findings", findings(name), {
            ("direct", DIRECT, None, True, 1), ("blocked_host", "/opt/box/box", "server.test", False, late),
        })  # fmt: skip
        proofs = {
            (d["latest"]["action"], d["latest"]["host"]): (d["count"], d.get("proof"))
            for d in fleet["denials"] if d["latest"]["boxName"] == box_of.get(name)
        }  # fmt: skip
        check(f"{name}: denials", proofs, {
            ("http:request", "server.test"): (6, {"held": 6, "sent": 0, "unclear": 0}),
            ("net:connect", "other.test"): (1, {"held": 1, "sent": 0, "unclear": 0}),
        })  # fmt: skip
    check("box with no telemetry: findings", findings(SILENT), {("unrecorded", "/opt/box/box", None, False, 1)})
    check("sensor", [(s["node"], s["healthy"], s["problems"]) for s in fleet["sensors"]], [(NODE, True, [])])
    print("\nPASS" if passed else "\nFAIL")
    sys.exit(not passed)


if __name__ == "__main__":
    main()
