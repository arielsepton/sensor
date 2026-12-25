"""Runs the cases of prove.py in Kubernetes pods, on a kind cluster of its own.

The kernel evidence comes from the sensor's records, after their way through the DaemonSet to an
OTLP receiver. Tetragon's own events are only a check on the sensor.
"""

import argparse
import collections
import concurrent.futures
import json
import os
import shutil
import subprocess
import sys
import time

from prove import IMAGE, OUT, ROOT, TETRAGON, case_windows, docker, kernel_connections, lost_events, report

CLUSTER = os.environ.get("CLUSTER", "box-sensor")
NODE = f"{CLUSTER}-control-plane"
SENSOR_IMAGE = "box-sensor"
KUBECONFIG = ROOT / ".kind" / CLUSTER
ENVIRONMENT = {**os.environ, "KUBECONFIG": str(KUBECONFIG)}
TETRAGON_POD = ("-n", "kube-system", "exec", "ds/tetragon", "-c", "tetragon", "--")


def call(*command, **options):
    result = subprocess.run(command, capture_output=True, text=True, env=ENVIRONMENT, **options)
    if result.returncode:
        raise SystemExit(f"{' '.join(command[:4])} failed: {result.stderr or result.stdout}")
    return result.stdout


def kubectl(*args, **options):
    return call("kubectl", *args, **options)


def up():
    if CLUSTER not in call("kind", "get", "clusters").split():
        KUBECONFIG.parent.mkdir(exist_ok=True)
        call("kind", "create", "cluster", "--name", CLUSTER, "--config", str(ROOT / "k8s/cluster.yaml"), "--wait", "90s")
    docker("build", "-q", "-t", IMAGE, "-f", str(ROOT / "fixture/Dockerfile"), str(ROOT))
    docker("build", "-q", "-t", SENSOR_IMAGE, str(ROOT / "sensor"))
    if not docker("images", "-q", TETRAGON):
        docker("pull", "-q", TETRAGON)
    archive = subprocess.Popen(
        ["docker", "save", "--platform", "linux/arm64", TETRAGON, f"{IMAGE}:latest", f"{SENSOR_IMAGE}:latest"],
        stdout=subprocess.PIPE
    )
    call("docker", "exec", "-i", NODE, "ctr", "-n", "k8s.io", "images", "import", "-", stdin=archive.stdout)
    call(
        "helm", "upgrade", "--install", "tetragon", "tetragon", "--repo", "https://helm.cilium.io",
        "--version", "1.8.0", "-n", "kube-system", "-f", "tetragon-values.yaml", "-f", "../k8s/tetragon-kind.yaml",
        "--wait", "--timeout", "90s", cwd=ROOT / "deploy",
    )  # fmt: skip
    kubectl("delete", "namespace", "boxes", "box-sensor", "--ignore-not-found", "--wait")
    kubectl("apply", "-f", str(ROOT / "k8s/server.yaml"), "-f", str(ROOT / "deploy/policy.yaml"))
    kubectl("-n", "boxes", "wait", "--for=condition=Ready", "pod/server", "pod/collector", "--timeout=60s")
    # A sensor that starts before the policy is active correctly reports a fault.
    active = """wget -qO- http://127.0.0.1:2112/metrics | grep -q '^tetragon_tracingpolicy_loaded{state="enabled"} 1'"""
    kubectl(*TETRAGON_POD, "sh", "-c", f"for i in $(seq 100); do {active} && exit; sleep 0.2; done; exit 1")
    manifest = (ROOT / "deploy/sensor.yaml").read_text()
    old = 'name: HUB_URL, value: ""'
    assert manifest.count(old) == 1
    kubectl("apply", "-f", "-", input=manifest.replace(old, 'name: HUB_URL, value: "http://collector.boxes:4318"'))
    kubectl("-n", "box-sensor", "rollout", "status", "ds/box-sensor", "--timeout=60s")
    address = kubectl("-n", "boxes", "get", "svc", "server", "-o", "jsonpath={.spec.clusterIP}")
    reach = f"for i in $(seq 50); do timeout 1 bash -c '</dev/tcp/{address}/18443' 2>/dev/null && exit; sleep 0.2; done; exit 1"
    kubectl("-n", "boxes", "exec", "server", "--", "bash", "-c", reach)
    return address


def box_pod(name, address, config="box", observe="true"):
    text = (ROOT / "k8s/box-pod.yaml").read_text()
    for old, new in (("NAME", name), ("OBSERVE", observe), ("SERVER_IP", address), ("CONFIG", config)):
        text = text.replace(old, new)
    return json.loads(kubectl("create", "--dry-run=client", "-o", "json", "-f", "-", input=text))


def run_pod(name, address, config="box", observe="true", command=None):
    manifest = box_pod(name, address, config, observe)
    if command:
        manifest["spec"]["containers"][0]["command"] = command
    kubectl("apply", "-f", "-", input=json.dumps(manifest))
    kubectl("-n", "boxes", "wait", "--for=jsonpath={.status.phase}=Succeeded", f"pod/{name}", "--timeout=90s")
    pod = json.loads(kubectl("-n", "boxes", "get", "pod", name, "-o", "json"))
    output = kubectl("-n", "boxes", "logs", name)
    return pod, output


def run_box(number, config, address):
    pod, output = run_pod(f"{config}-{number}", address, config)
    folder = OUT / "runs" / str(number)
    folder.mkdir(parents=True, exist_ok=True)
    output, _, decisions = output.partition("\nDECISIONS\n")
    (folder / f"{config}.log").write_text(output)
    if decisions.strip():
        (folder / "box-main.jsonl").write_text(decisions)
    return {
        "container": pod["status"]["containerStatuses"][0]["containerID"].removeprefix("containerd://"),
        "uid": pod["metadata"]["uid"], "address": pod["status"]["podIP"],
        "windows": case_windows(output), "folder": folder,
    }  # fmt: skip


def run_early(number, address):
    """A pod that connects from its first moment on, to find when Tetragon starts to see it."""
    connect = "timeout 1 bash -c '</dev/tcp/server.test/18443'"
    command = ["bash", "-c", f"for i in $(seq 40); do {connect}; sleep 0.05; done; true"]
    return run_pod(f"early-{number}", address, command=command)[0]


def blind_time(pod, connections, log):
    """Connections that Tetragon missed, their total, and seconds until the first one it saw."""
    prefix = pod["status"]["podIP"] + ":"
    accepted = [e for e in log if e["event"] == "accepted" and e["client"].startswith(prefix)]
    seen = [c for c in connections if c["pod"].get("uid") == pod["metadata"]["uid"]]
    seconds = (min(c["at"] for c in seen) - min(e["at"] for e in accepted)) / 1e9 if seen else None
    return len(accepted) - len(seen), len(accepted), seconds


def sensor_connections(records):
    """The last record of each connection, in the form that prove.py compares."""
    latest = {}
    for record in records:
        if record["scope"] == "box-sensor.network":
            latest[record["box_sensor.connection.id"]] = {
                name.removeprefix("box_sensor.connection."): value for name, value in record.items()
            }
    return [
        {
            "at": r["started_at"], "container": r["container.id"].removeprefix("containerd://"),
            "pid": r["box_sensor.process.container_pid"], "binary": r["process.executable.path"],
            "role": {"box": "gateway"}.get(r["role"], r["role"]), "connected": r["connected"],
            "bytes": r["bytes_sent"], "client": f"{r['network.local.address']}:{r['network.local.port']}",
            "pod": {"uid": r["k8s.pod.uid"]},
        }
        for r in latest.values()
    ]  # fmt: skip


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--runs", type=int, default=1)
    parser.add_argument("--parallel", type=int, default=5)
    parser.add_argument("--keep", action="store_true", help="leave the cluster running")
    options = parser.parse_args()
    shutil.rmtree(OUT, ignore_errors=True)
    try:
        address = up()
        with concurrent.futures.ThreadPoolExecutor(options.parallel) as pool:
            numbers = range(options.runs)
            boxes = [pool.submit(run_box, n, config, address) for n in numbers for config in ("box", "box-lost")]
            early = [pool.submit(run_early, n, address) for n in numbers]
            unlabelled = pool.submit(run_pod, "unlabelled", address, "box", "false")
            runs, early = [job.result() for job in boxes], [job.result() for job in early]
            unlabelled = unlabelled.result()[0]
        time.sleep(4)
        events = kubectl(*TETRAGON_POD, "sh", "-c", "cat /var/log/tetragon/tetragon*.log")
        (OUT / "events.json").write_text(events)
        lost = lost_events(kubectl(*TETRAGON_POD, "wget", "-qO-", "http://127.0.0.1:2112/metrics"))
        log = [json.loads(line) for line in kubectl("-n", "boxes", "logs", "server", "--tail=-1").splitlines()]
        records = [json.loads(x) for x in kubectl("-n", "boxes", "logs", "collector", "--tail=-1").splitlines()]
        sensor_log = kubectl("-n", "box-sensor", "logs", "ds/box-sensor", "--tail=-1")
    finally:
        if not options.keep:
            call("kind", "delete", "cluster", "--name", CLUSTER)

    (OUT / "sensor.jsonl").write_text("\n".join(map(json.dumps, records)))
    kernel, connections = kernel_connections(events), sensor_connections(records)
    requests = [entry for entry in log if entry["event"] == "request"]
    misplaced = 0
    for run in runs:
        mine = [c for c in connections if run["container"].startswith(c["container"])]
        misplaced += sum(c["pod"].get("uid") != run["uid"] for c in mine)
        run["pids"] = {c["pid"]: c["pid"] for c in mine if c["role"] == "gateway"}
    passed = report(runs, connections, requests, lost)

    observed = {c["pod"].get("uid") for c in connections}
    outside = [r for r in requests if r["client"].startswith(unlabelled["status"]["podIP"] + ":")]
    scoped = bool(outside) and unlabelled["metadata"]["uid"] not in observed
    print(f"Connections with the wrong pod: {misplaced}")
    print(f"Unlabelled pod: {len(outside)} requests at the server, {'no' if scoped else 'SOME'} kernel events")
    blind = [blind_time(pod, kernel, log) for pod in early]
    late = sorted(seconds for *_, seconds in blind if seconds is not None)
    print(f"New pods that connect at once: Tetragon missed {sum(b[0] for b in blind)} of {sum(b[1] for b in blind)}")
    if late:
        print(f"  first seen after {late[0]:.2f} s to {late[-1]:.2f} s, median {late[len(late) // 2]:.2f} s")
    print(f"  pods never seen: {len(blind) - len(late)} of {len(blind)}")

    pods = {run["uid"] for run in runs} | {pod["metadata"]["uid"] for pod in early}
    facts = lambda items: collections.Counter(  # noqa: E731
        (c["at"], c["client"], c["connected"], c["bytes"]) for c in items if c["pod"].get("uid") in pods
    )
    same = facts(kernel) == facts(connections)
    print(f"Sensor records equal Tetragon's events: {same} ({facts(kernel).total()} connections)")
    health = [r for r in records if r["scope"] == "box-sensor.health"]
    healthy = bool(health) and all(r["box_sensor.health.healthy"] for r in health)
    print(f"Sensor health records: {len(health)}, all healthy: {healthy}")
    print(f"Failed deliveries that the sensor repeated: {sensor_log.count('export:')}")
    sys.exit(not (passed and scoped and same and healthy and not misplaced))


if __name__ == "__main__":
    main()
