"""Runs Box in Docker and compares its records with the kernel evidence and the server log."""

import argparse
import calendar
import collections
import concurrent.futures
import json
import pathlib
import re
import shutil
import subprocess
import sys
import time

ROOT = pathlib.Path(__file__).parent
OUT = ROOT / "out"
TETRAGON = "quay.io/cilium/tetragon:v1.8.0"
IMAGE = "box-sensor-fixture"
SENSOR, SERVER = "box-sensor-tetragon", "box-sensor-server"
GATEWAY = "/opt/box/box"

Expected = collections.namedtuple("Expected", "box kernel server")
NET, HTTP = "net:connect", "http:request"
EXPECTED = {
    "permitted": Expected([(HTTP, "permit"), (NET, "permit")], [("gateway", True, True)], ["GET"]),
    "request_denied": Expected([(HTTP, "deny"), (NET, "permit")], [("gateway", True, False)], []),
    "host_denied": Expected([(NET, "deny")], [], []),
    "direct_egress": Expected([("egress:native", "permit")], [("direct", True, True)], ["GET"]),
    "closed_port": Expected([(NET, "permit")], [("gateway", False, False)], []),
    "two_requests": Expected(
        [(HTTP, "deny"), (HTTP, "permit"), (NET, "permit"), (NET, "permit")],
        [("gateway", True, False), ("gateway", True, True)],
        ["GET"],
    ),
    "concurrent": Expected(
        [(HTTP, "deny")] * 4 + [(HTTP, "permit")] * 4 + [(NET, "permit")] * 8,
        [("gateway", True, False)] * 4 + [("gateway", True, True)] * 4,
        ["GET"] * 4,
    ),
    "telemetry_lost": Expected([], [("gateway", True, True)], ["GET"]),
}


def docker(*args, check=True):
    return subprocess.run(["docker", *args], check=check, capture_output=True, text=True).stdout


def down():
    if names := docker("ps", "-aq", "--filter", "label=box-sensor").split():
        docker("rm", "-f", *names)
    docker("network", "rm", "box-sensor", check=False)


def up():
    down()
    shutil.rmtree(OUT, ignore_errors=True)
    (OUT / "tetragon").mkdir(parents=True)
    docker("build", "-q", "-t", IMAGE, "-f", str(ROOT / "fixture/Dockerfile"), str(ROOT))
    docker("network", "create", "--label", "box-sensor", "box-sensor")
    docker(
        "run", "-d", "--name", SENSOR, "--label", "box-sensor", "--memory", "700m",
        "--pid=host", "--cgroupns=host", "--privileged", "-v", "/sys/kernel:/sys/kernel",
        "-v", f"{ROOT}/tetragon:/policy:ro", "-v", f"{OUT}/tetragon:/export",
        TETRAGON, "/usr/bin/tetragon", "--tracing-policy", "/policy/connections.yaml",
        "--export-filename", "/export/events.json", "--export-file-perm", "644",
        "--export-allowlist", '{"event_set":["PROCESS_KPROBE"]}',
        "--redaction-filters", '{"redact":["(?s)(.+)"]}',
        "--enable-process-ns", "--metrics-server", "127.0.0.1:2112",
    )  # fmt: skip
    docker(
        "run", "-d", "--name", SERVER, "--label", "box-sensor", "--memory", "128m",
        "--network", "box-sensor", "--network-alias", "server.test", "--network-alias", "other.test",
        IMAGE, "python3", "/fixture/server.py",
    )  # fmt: skip
    for _ in range(60):
        logs = subprocess.run(["docker", "logs", SENSOR], capture_output=True, text=True)
        if "Listening for events" in logs.stdout + logs.stderr:
            return
        time.sleep(0.5)
    raise SystemExit("Tetragon did not start. See `docker logs box-sensor-tetragon`.")


def gateway_pids(container_pid):
    """Host process ID of each Box process in a container, by its process ID inside it."""
    script = (
        'ns=$(readlink /proc/$1/ns/pid) && for p in /proc/[0-9]*; do '
        '[ "$(readlink $p/ns/pid 2>/dev/null)" = "$ns" ] && [ "$(cat $p/comm)" = box ] '
        "&& grep NSpid $p/status; done; true"
    )
    lines = docker("exec", SENSOR, "sh", "-c", script, "sh", container_pid).splitlines()
    return {int(line.split()[-1]): int(line.split()[1]) for line in lines}


def case_windows(output):
    return {
        case: (int(float(begin) * 1e9), int(float(end) * 1e9))
        for case, begin, end in re.findall(r"^CASE (\S+) (\S+) (\S+)", output, re.M)
    }


def run_box(number, config):
    name = f"box-sensor-box-{number}-{config}"
    folder = OUT / "runs" / str(number)
    folder.mkdir(parents=True, exist_ok=True)
    folder.chmod(0o777)
    docker(
        "run", "-d", "--name", name, "--label", "box-sensor", "--memory", "256m",
        "--network", "box-sensor", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
        "--security-opt", "seccomp=unconfined", "--security-opt", "systempaths=unconfined",
        "-e", "SSL_CERT_FILE=/certs/ca.pem", "-v", f"{folder}:/out", IMAGE,
        "timeout", "40", GATEWAY, "run", "--config", f"/fixture/{config}.toml",
    )  # fmt: skip
    container, pid, address = docker(
        "inspect", "-f",
        '{{.Id}} {{.State.Pid}} {{(index .NetworkSettings.Networks "box-sensor").IPAddress}}', name,
    ).split()  # fmt: skip
    pids = {}
    for _ in range(20):
        if pids := gateway_pids(pid):
            break
        time.sleep(0.1)
    docker("wait", name)
    result = subprocess.run(["docker", "logs", name], capture_output=True, text=True)
    (folder / f"{config}.log").write_text(result.stdout + result.stderr)
    windows = case_windows(result.stdout)
    docker("rm", name)
    return {"container": container, "address": address, "pids": pids, "windows": windows, "folder": folder}


def nanoseconds(timestamp):
    seconds, fraction = timestamp.rstrip("Z").split(".")
    whole = time.strptime(seconds, "%Y-%m-%dT%H:%M:%S")
    return calendar.timegm(whole) * 10**9 + int(fraction.ljust(9, "0"))


def kernel_connections(events):
    connections, open_sockets = [], {}
    for line in events.splitlines():
        event = json.loads(line)
        probe = event["process_kprobe"]
        process, call = probe["process"], probe["function_name"]
        sock = probe["args"][0]["sock_arg"]
        if "dport" not in sock:
            continue
        key = tuple(sock[k] for k in ("saddr", "sport", "daddr", "dport"))
        if call == "tcp_connect":
            open_sockets[key] = {
                "at": nanoseconds(event["time"]), "container": process.get("docker", ""),
                "pid": process["pid"], "binary": process["binary"],
                "network": process.get("ns", {}).get("net", {}).get("inum"), "client": f"{key[0]}:{key[1]}",
                "connected": False, "bytes": 0, "pod": process.get("pod", {}),
            }  # fmt: skip
            connections.append(open_sockets[key])
        elif connection := open_sockets.get(key):
            # Not tcp_finish_connect: after a lost packet it runs under another process,
            # and Tetragon's pod filter drops it.
            connection["connected"] |= sock["state"] not in ("TCP_SYN_SENT", "TCP_CLOSE")
            if call == "tcp_sendmsg":
                connection["bytes"] += probe["args"][1]["int_arg"]
            elif call == "tcp_close":
                del open_sockets[key]
    return connections


def box_decisions(folder):
    path = folder / "box-main.jsonl"
    for line in path.read_text().splitlines() if path.exists() else []:
        for resource in json.loads(line).get("resourceLogs", []):
            for scope in resource["scopeLogs"]:
                for record in scope["logRecords"]:
                    values = {a["key"]: next(iter(a["value"].values())) for a in record["attributes"]}
                    if "strands.box.policy.action" in values:
                        yield {
                            "at": int(record["timeUnixNano"]),
                            "action": values["strands.box.policy.action"],
                            "verdict": values["strands.box.policy.verdict"],
                            "request": values.get("strands.box.request.id"),
                            "path": "/" + values["strands.box.policy.resource"].partition("/")[2],
                        }


def role_of(connection, gateways):
    if "role" in connection:
        return connection["role"]
    if connection["pid"] in gateways:
        return "gateway"
    networks = {c["network"] for c in gateways.values()}
    return "direct" if connection["network"] in networks else "contained"


def join(decisions, connections, pids):
    """Pairs each connect decision with the next connection that its gateway opened.

    The time in the request ID does not work here: it is taken before the DNS lookup.
    A pair is uncertain if another decision was also waiting for its connection.
    """
    pairs, free = [], sorted(connections, key=lambda c: c["at"])
    for decision in sorted(decisions, key=lambda d: d["at"]):
        pid = int(decision["request"].split("-")[1])
        match = next((c for c in free if c["pid"] == pids.get(pid) and c["at"] >= decision["at"]), None)
        if match:
            free.remove(match)
        pairs.append((decision, match))
    waits = [(d["at"], c["at"]) for d, c in pairs if c]
    return [
        (d, c, c is not None and sum(start <= c["at"] and d["at"] <= end for start, end in waits) == 1)
        for d, c in pairs
    ]


def examine(run, connections, requests):
    """Each case as Box, the kernel and the server saw it, and the joins that were wrong."""
    mine = [c for c in connections if c["container"] and run["container"].startswith(c["container"])]
    gateways = {c["pid"]: c for c in mine if c["pid"] in run["pids"].values()}
    decisions = list(box_decisions(run["folder"])) if "permitted" in run["windows"] else []
    connects = [d for d in decisions if (d["action"], d["verdict"]) == (NET, "permit")]
    matches = {d["request"]: (c, certain) for d, c, certain in join(connects, mine, run["pids"])}
    paths = {r["client"]: r["path"] for r in requests}
    cases, joins = {}, collections.Counter()
    for case, (begin, end) in run["windows"].items():
        during = lambda items: [i for i in items if begin <= i["at"] <= end]
        seen = [d for d in during(decisions) if d["action"] in (NET, HTTP, "egress:native")]
        sockets = during(mine)
        cases[case] = Expected(
            sorted((d["action"], d["verdict"]) for d in seen),
            sorted((role_of(c, gateways), c["connected"], c["bytes"] > 0) for c in sockets),
            [r["method"] for r in during(requests) if r["client"].startswith(run["address"] + ":")],
        )
        for decision in seen:
            if decision["action"] == HTTP:
                match, certain = matches.get(decision["request"], (None, True))
                sent = decision["path"] if decision["verdict"] == "permit" else None
                right = match is not None and match in sockets and paths.get(match["client"]) == sent
                joins["certain" if certain else "uncertain", right] += 1
    return cases, joins


def lost_events(text):
    pattern = r"^(tetragon_\w*(?:missed|lost|dropped)\w*(?:\{.*\})?) (\S+)$"
    return {name: float(value) for name, value in re.findall(pattern, text, re.M) if float(value)}


def show(expected):
    kernel = ", ".join(
        f"{role}: {'connected' if up else 'not connected'}, {'data sent' if sent else '0 bytes'}"
        for role, up, sent in dict.fromkeys(expected.kernel)
    )
    box = ", ".join(f"{action} {verdict}" for action, verdict in dict.fromkeys(expected.box))
    return box or "no record", kernel or "no connection", f"{len(expected.server)} request(s)"


def report(runs, connections, requests, lost):
    matched, joins, differences = collections.Counter(), collections.Counter(), []
    total = len({run["folder"] for run in runs})
    for run in runs:
        cases, run_joins = examine(run, connections, requests)
        joins += run_joins
        for case, actual in cases.items():
            if actual == EXPECTED[case]:
                matched[case] += 1
            else:
                differences.append((run["folder"].name, case, actual))
    print(f"{'CASE':<18} {'MATCH':<7} {'BOX':<46} {'KERNEL':<62} SERVER")
    for case, expected in EXPECTED.items():
        box, kernel, server = show(expected)
        print(f"{case:<18} {f'{matched[case]}/{total}':<7} {box:<46} {kernel:<62} {server}")
    for number, case, actual in differences:
        print(f"\nrun {number}, {case}: expected {EXPECTED[case]}\n  but saw {actual}")
    print("\nDecisions joined to the right connection")
    for kind in ("certain", "uncertain"):
        right, wrong = joins[kind, True], joins[kind, False]
        print(f"  {kind}: {right} of {right + wrong} correct")
    print(f"Events that Tetragon lost: {lost or 'none reported'}")
    complete = all(matched[case] == total for case in EXPECTED)
    complete = complete and not joins["certain", False]
    print("\nPASS" if complete else "\nFAIL")
    return complete


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--runs", type=int, default=1)
    parser.add_argument("--parallel", type=int, default=4)
    parser.add_argument("--keep", action="store_true", help="leave the containers running")
    options = parser.parse_args()
    up()
    try:
        with concurrent.futures.ThreadPoolExecutor(options.parallel) as pool:
            jobs = [(n, config) for n in range(options.runs) for config in ("box", "box-lost")]
            runs = list(pool.map(lambda job: run_box(*job), jobs))
        time.sleep(1.5)
        connections = kernel_connections((OUT / "tetragon/events.json").read_text())
        log = [json.loads(line) for line in docker("logs", SERVER).splitlines()]
        requests = [entry for entry in log if entry["event"] == "request"]
        lost = lost_events(docker("exec", SENSOR, "wget", "-qO-", "http://127.0.0.1:2112/metrics"))
    finally:
        if not options.keep:
            down()
    sys.exit(not report(runs, connections, requests, lost))


if __name__ == "__main__":
    main()
