package main

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	boxBinary = "/opt/box/box"
	server    = "10.96.142.161"
)

var recordedPod = Pod{
	Namespace:   "boxes",
	Name:        "box-0",
	UID:         "f37b158c-32b2-473b-826f-9af58e0c2366",
	Container:   "box",
	ContainerID: "containerd://2443632432f3a258434abab1811cd281c4799f40ada11b1330bda0701c394d32",
}

func at(t *testing.T, text string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, text)
	require.NoError(t, err)
	return parsed
}

func recordedEvents(t *testing.T) []kernelEvent {
	t.Helper()
	content, err := os.ReadFile("testdata/events.jsonl")
	require.NoError(t, err)
	var events []kernelEvent
	for line := range bytes.Lines(content) {
		event, err := parseEvent(line)
		require.NoError(t, err)
		events = append(events, event)
	}
	return events
}

func recordedConnection(t *testing.T, role Role, binary string, pid, localPort, remotePort int, started string) Connection {
	t.Helper()
	key := endpoints{"10.244.0.6", localPort, server, remotePort}
	pod := recordedPod
	return Connection{
		ID: connectionID("node-1", key, at(t, started)), Pod: &pod, Role: role, Binary: binary, ContainerPID: pid,
		LocalAddress: "10.244.0.6", LocalPort: localPort, RemoteAddress: server, RemotePort: remotePort,
		State: StateClosed, StartedAt: at(t, started),
	}
}

func TestTrackerReportsRealConnections(t *testing.T) {
	now := at(t, "2026-12-25T10:12:14Z")
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	for _, event := range recordedEvents(t) {
		tracker.Add(event, now)
	}
	permitted := recordedConnection(t, RoleBox, boxBinary, 12, 33878, 18443, "2026-12-25T10:12:11.814923708Z")
	permitted.Connected, permitted.BytesSent = true, 449
	permitted.EndedAt = new(at(t, "2026-12-25T10:12:11.859897166Z"))

	denied := recordedConnection(t, RoleBox, boxBinary, 12, 33894, 18443, "2026-12-25T10:12:12.163669417Z")
	denied.Connected = true
	denied.EndedAt = new(at(t, "2026-12-25T10:12:12.165398583Z"))

	direct := recordedConnection(t, RoleDirect, "/opt/fixture/direct-client", 2, 33896, 18443, "2026-12-25T10:12:12.797648Z")
	direct.Connected, direct.BytesSent = true, 1795
	direct.EndedAt = new(at(t, "2026-12-25T10:12:12.840732709Z"))

	assert.Equal(t, []Connection{permitted, denied, direct}, tracker.Report(now))

	refused := recordedConnection(t, RoleBox, boxBinary, 12, 36970, 18444, "2026-12-25T10:12:13.146518876Z")
	refused.State = StateConnecting
	assert.Equal(t, []Connection{refused}, tracker.Report(now.Add(firstReportAfter)))

	refused.State = StateClosed
	assert.Equal(t, []Connection{refused}, tracker.Report(now.Add(connectTimeout+time.Second)))
	assert.Zero(t, tracker.Open())
}

func TestTrackerUpdatesAnOpenConnection(t *testing.T) {
	events, now := recordedEvents(t), at(t, "2026-12-25T10:12:14Z")
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	want := recordedConnection(t, RoleBox, boxBinary, 12, 33878, 18443, "2026-12-25T10:12:11.814923708Z")
	want.State, want.Connected, want.BytesSent = StateOpen, true, 238

	tracker.Add(events[0], now)
	tracker.Add(events[1], now)
	assert.Empty(t, tracker.Report(now))
	now = now.Add(firstReportAfter)
	assert.Equal(t, []Connection{want}, tracker.Report(now))

	tracker.Add(events[2], now)
	assert.Empty(t, tracker.Report(now), "before the next update is due")
	now = now.Add(10 * time.Second)
	want.BytesSent = 318
	assert.Equal(t, []Connection{want}, tracker.Report(now))
	assert.Empty(t, tracker.Report(now.Add(time.Hour)), "without a change")
}

func TestTrackerCountsClosesWithoutAnOpening(t *testing.T) {
	events, now := recordedEvents(t), at(t, "2026-12-25T10:12:14Z")
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	for _, event := range events[1:5] {
		tracker.Add(event, now)
	}
	assert.Empty(t, tracker.Report(now.Add(time.Hour)))
	assert.EqualValues(t, 1, tracker.Unseen)
}

func TestTrackerIgnoresLoopback(t *testing.T) {
	now := at(t, "2026-12-25T10:12:14Z")
	for _, address := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1"} {
		tracker := NewTracker("node-1", boxBinary, 10*time.Second)
		for _, event := range recordedEvents(t)[:5] {
			event.Kprobe.Args[0].Socket.RemoteAddress = address
			tracker.Add(event, now)
		}
		assert.Empty(t, tracker.Report(now.Add(time.Hour)), address)
		assert.Zero(t, tracker.Unseen, address)
	}
}

func TestTrackerIgnoresAListeningSocket(t *testing.T) {
	event, err := parseEvent([]byte(`{"process_kprobe":{"function_name":"tcp_close","process":{"binary":"/opt/box/box"},` +
		`"args":[{"sock_arg":{"saddr":"0.0.0.0","daddr":"0.0.0.0","sport":8080,"state":"TCP_LISTEN"}}]},"time":"2026-12-25T10:12:14Z"}`))
	require.NoError(t, err)
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	tracker.Add(event, event.Time)
	assert.Zero(t, tracker.Unseen)
}

func TestTrackerEndsARefusedConnection(t *testing.T) {
	event := func(function, sock, at string) kernelEvent {
		parsed, err := parseEvent(fmt.Appendf(nil,
			`{"process_kprobe":{"function_name":%q,"process":{"binary":"/opt/box/box"},"args":[{"sock_arg":%s}]},"time":%q}`,
			function, sock, at))
		require.NoError(t, err)
		return parsed
	}
	const opened, ended = "2026-12-25T10:25:26.511756Z", "2026-12-25T10:25:26.511817Z"
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	tracker.Add(event("tcp_connect", `{"saddr":"10.244.0.22","daddr":"10.96.212.128","sport":41162,"dport":18444,`+
		`"cookie":"18446462606714220096","state":"TCP_SYN_SENT"}`, opened), at(t, opened))
	tracker.Add(event("tcp_close", `{"saddr":"0.0.0.0","daddr":"10.96.212.128",`+
		`"cookie":"18446462606714220096","state":"TCP_CLOSE"}`, ended), at(t, ended))
	assert.Equal(t, []Connection{{
		ID:   connectionID("node-1", endpoints{"10.244.0.22", 41162, "10.96.212.128", 18444}, at(t, opened)),
		Role: RoleBox, Binary: boxBinary, LocalAddress: "10.244.0.22", LocalPort: 41162,
		RemoteAddress: "10.96.212.128", RemotePort: 18444, State: StateClosed,
		StartedAt: at(t, opened), EndedAt: new(at(t, ended)),
	}}, tracker.Report(at(t, ended)))
	assert.Zero(t, tracker.Open())
}

func TestTrackerKeepsBothConnectionsWhenAPortIsReused(t *testing.T) {
	events, now := recordedEvents(t), at(t, "2026-12-25T10:12:14Z")
	tracker := NewTracker("node-1", boxBinary, 10*time.Second)
	again := events[0]
	again.Time = again.Time.Add(time.Minute)
	tracker.Add(events[0], now)
	tracker.Add(again, now)

	first := recordedConnection(t, RoleBox, boxBinary, 12, 33878, 18443, "2026-12-25T10:12:11.814923708Z")
	second := recordedConnection(t, RoleBox, boxBinary, 12, 33878, 18443, "2026-12-25T10:13:11.814923708Z")
	second.State = StateConnecting
	assert.Equal(t, []Connection{first, second}, tracker.Report(now.Add(firstReportAfter)))
}
