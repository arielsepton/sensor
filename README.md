# Box sensor

Box says what it decided. The sensor says what happened.

The sensor observes the network traffic of a [Strands Box](https://github.com/strands-agents/box) from outside the box. It reads the kernel events of [Tetragon](https://github.com/cilium/tetragon), and writes one record for each outbound TCP connection: which box, which process, where to, how many bytes, and whether it went through Box's gateway or around it.

## How it works

![Box and Box Sensor each send OpenTelemetry records to the Strands Fleet hub, which compares them](docs/data-flow.svg)

1. **Box** decides on each request, and sends its decisions as OpenTelemetry (OTLP) logs and traces.
2. **Tetragon** uses eBPF to see each TCP connection that leaves the pod, also those of a tool that goes around Box.
3. **Box Sensor** makes one record for each connection, and sends it as an OTLP log.
4. **The Strands Fleet hub** compares what Box decided with what happened. Another OTLP receiver can store the sensor's records, but it does not make this comparison.

## Install on Kubernetes

The sensor is a DaemonSet with one pod on each node. It needs no kernel rights and no Kubernetes API access. It reads Tetragon's event file through a read-only mount. Tetragon needs `SYS_ADMIN` and `SYS_PTRACE`, so a cluster administrator must install it.

1. Build the image from `sensor/` as `box-sensor:latest`, and make it available to the nodes.
2. Install Tetragon v1.8.0 with `deploy/tetragon-values.yaml`:
   ```bash
   helm install tetragon tetragon --repo https://helm.cilium.io --version 1.8.0 -n kube-system -f deploy/tetragon-values.yaml
   ```
3. Set the namespace in `deploy/policy.yaml`, and apply it. It observes pods with the label `box-sensor/observe: "true"`.
4. Set `HUB_URL` in `deploy/sensor.yaml`, and apply it. With an empty address, the sensor writes JSON lines to its log.

## Records

The sensor sends OTLP logs as JSON to `<HUB_URL>/v1/logs`. The field names are in `sensor/otlp.go`.

- **Connection** (`box-sensor.network`): a record has an ID. A later record with the same ID replaces the earlier one. An open connection gets an update each 10 seconds if it changed. After a restart, the sensor can send a record again with the same ID.
- **Role:** `box` is Box's own trusted process, which is its gateway but also its telemetry export. `direct` is any other process.
- **Health** (`box-sensor.health`): sent each 30 seconds. It reports if Tetragon answers, if its policy is active, and if events or records were lost. Without a recent healthy record, "no connections" proves nothing.

If the receiver is away, the sensor keeps up to 20,000 records, tries again, and counts what it drops.

## Prove it

The test runs a real Box v0.4.1 and compares three sources for each case: Box's decision records, the kernel evidence, and the log of the test server. In Kubernetes, the kernel evidence goes through the full chain: Tetragon, the sensor, and an OTLP receiver that fails twice first.

```bash
make demo
make demo RUNS=20
make demo-k8s
make demo-hub
```

It needs Docker on ARM64, Python 3 and `gh`. `demo-k8s` also needs `kind`, `kubectl` and `helm`. `demo-hub` also needs Go and the source of the Strands Fleet hub, by default in `../strands-fleet-sensor/hub`. It sends live records of two real boxes and the sensor to that hub, and checks what the hub finds. The sensor's unit tests run with `go test .` in `sensor/`. Tested on Docker Desktop for Mac, kernel 7.0.14, Kubernetes 1.37.

`demo` runs Tetragon as a **privileged** container that watches the whole Docker VM. `demo-k8s` creates a kind cluster named `box-sensor` with its own kubeconfig file, installs Tetragon with its Helm chart (not privileged, but with `SYS_ADMIN` and `SYS_PTRACE`), and observes all outbound TCP connections of the pods with the label. In `demo`, the probes only report connections to ports 18443 and 18444. Process arguments are redacted in both. Each run removes its containers or its cluster at the end.

## See it live

`make demo-ui` starts a kind cluster named `box-demo` that stays, with five real boxes, the sensor, and the Strands Fleet hub with its UI on <http://127.0.0.1:5190/>. Each box gets the newest policy of the hub when its pod starts. All hosts of the agents are the test server in the cluster, so no request leaves it.

1. **A block that is not in effect yet.** Open Dropbox on the map, and block it. The boxes that use it get an amber line, because they still run with the older policy. Delete a pod, and its new box loads the block:
   ```bash
   KUBECONFIG=.kind/box-demo kubectl -n boxes delete pod -l app=docs-writer
   ```
2. **A tool that goes around Box.** `release-notes` runs a tool with `contain_egress = false`. The map shows it as a dashed red line. In the Observed tab, "Block in policy" adds a rule that stops Box from starting the tool. Restart the box with `-l app=release-notes` to load it.
3. **A denial that held.** In the Blocked tab, `docs-writer` and `code-review` have denied requests, and the sensor saw 0 bytes leave.
4. **A box that missed a restart.** The demo blocks Slack after `triage-bot` starts, so this box still sends data to Slack.
5. **A box that reports nothing.** `invoice-bot` sends no records to the hub. Only the sensor sees its traffic, as "No decision" in the Observed tab.

Ctrl-C stops the UI, not the cluster. This opens the UI again:

```bash
KUBECONFIG=.kind/box-demo kubectl -n boxes port-forward pod/hub 5190:4319
```

`make demo-ui` always starts with a new cluster, and `make demo-ui-down` deletes it. "Simulate an attack" does not work with these boxes.

## Result

Every case matched in 20 of 20 runs, in Docker and in Kubernetes. In Kubernetes, every connection had the right pod, and a pod without the label gave no events. The sensor's records were equal to Tetragon's raw events for all 1,080 connections, across a rotation of the event file.

| Case | Box record | Kernel | Server |
| --- | --- | --- | --- |
| Permitted request | permit | gateway connects, sends data | request |
| Denied request | deny | gateway connects, **0 bytes** | no request |
| Denied host | deny | no connection | nothing |
| Tool with `contain_egress = false` | the tool started, no destination | another process connects, sends data | request |
| Closed port | permit | attempt, not connected | nothing |
| Permitted, then denied | permit, deny | two connections, one with 0 bytes | one request |
| Four permitted and four denied at once | 4 permits, 4 denies | eight connections, four with 0 bytes | four requests |
| Telemetry endpoint down | **none** | gateway connects, sends data | request |

## What we learned

- **A connection does not mean that a request was sent.** Box connects to the server before it decides on the HTTP request. Bytes sent is the signal.
- **One HTTP request is one connection.** Box closes the connection after each request, so bytes from two requests never mix. WebSocket is not tested.
- **Decisions join to connections.** `strands.box.request.id` holds the gateway's process ID inside the container, and `NSpid` maps it to the host. The connection usually opens about 30 microseconds after the `net:connect` decision. The time inside the request ID does not work: it is taken before the DNS lookup, and paired only 4 of 8 simultaneous requests correctly.
- **Overlapping decisions are uncertain.** If a second decision comes before the first connection opens, the two can swap. This happened to 2 of 160 simultaneous decisions in one run. The code marks such pairs as uncertain. All other pairs were correct.
- **Do not use `tcp_finish_connect` with a pod filter.** After a lost packet, the kernel finishes the connection while another process runs, and the filter drops the event. This happened to 16 of 16 retried connections in a test. The socket state on the later events is reliable.
- **The first 50 ms of a pod are blind.** In 20 of 20 pods that connected at once, Tetragon missed the first connection and saw the next one, about 50 ms later. Box starts more slowly than that, so its connections were all seen. Tetragon's runtime hooks are meant to close this gap. They are not tested here.
- **A refused connection loses its ports.** The kernel clears them before the close, so the sensor matches the socket's kernel ID.
- **Tetragon is enough.** No custom eBPF is needed for these signals.

## Limits

- The join uses the order of events and an undocumented ID format. The local port of the connection in Box's record would make it exact.
- Two denied connections that are open at the same time look the same, so a swap between them would not be noticed.
- The sensor does not match connections to decisions. The hub does that.
- The sensor checks Tetragon each 30 seconds, so it can miss a shorter Tetragon restart. Connections that were open during a restart are counted as `connections_unseen`, not reported.
- Each send call is one kernel event. The cost at high traffic is not measured.
- `tcp_sendmsg` gives the bytes that the process asked to send, TLS included.
- The gateway is recognized by its process ID and its network namespace. A process that takes over the gateway looks like the gateway.
- Not tested: several nodes, managed Kubernetes, other kernels, x86-64, high load, WebSocket, HTTP/2, IPv6 and UDP.
