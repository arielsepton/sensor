package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

type Role string

const (
	// RoleBox is Box's own trusted process: its gateway, and also its telemetry export.
	RoleBox Role = "box"
	// RoleDirect is any other process that reached the network without the gateway.
	RoleDirect Role = "direct"
)

type State string

const (
	StateConnecting State = "connecting"
	StateOpen       State = "open"
	StateClosed     State = "closed"
)

type Pod struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	UID         string `json:"uid"`
	Container   string `json:"container"`
	ContainerID string `json:"container_id"`
}

// Connection is one outbound TCP connection. A later record with the same ID replaces it.
type Connection struct {
	ID            string     `json:"id"`
	Pod           *Pod       `json:"pod,omitempty"`
	Role          Role       `json:"role"`
	Binary        string     `json:"binary"`
	ContainerPID  int        `json:"container_pid,omitempty"`
	LocalAddress  string     `json:"local_address"`
	LocalPort     int        `json:"local_port"`
	RemoteAddress string     `json:"remote_address"`
	RemotePort    int        `json:"remote_port"`
	State         State      `json:"state"`
	Connected     bool       `json:"connected"`
	BytesSent     int64      `json:"bytes_sent"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
}

const (
	firstReportAfter = 2 * time.Second
	// Linux gives up on an unanswered connection after about 127 seconds by default.
	connectTimeout = 130 * time.Second
	idleTimeout    = 24 * time.Hour
	maxTracked     = 50_000
)

type endpoints struct {
	localAddress  string
	localPort     int
	remoteAddress string
	remotePort    int
}

type tracked struct {
	Connection
	cookie  string
	changed bool
	due     time.Time
	touched time.Time
}

// Tracker turns kernel events into connections. It is not safe for concurrent use.
type Tracker struct {
	node        string
	boxBinary   string
	reportEvery time.Duration
	open        map[endpoints]*tracked
	closed      []Connection

	// Unseen counts connections that closed without a known opening: inbound ones, and ones that
	// opened before the sensor or Tetragon watched them.
	Unseen int64
	// Untracked counts connections that the sensor ignored because it already tracked too many.
	Untracked int64
}

func NewTracker(node, boxBinary string, reportEvery time.Duration) *Tracker {
	return &Tracker{node: node, boxBinary: boxBinary, reportEvery: reportEvery, open: map[endpoints]*tracked{}}
}

func (t *Tracker) Open() int { return len(t.open) }

func (t *Tracker) Add(event kernelEvent, now time.Time) {
	if event.Kprobe == nil || len(event.Kprobe.Args) == 0 || event.Kprobe.Args[0].Socket == nil {
		return
	}
	sock := *event.Kprobe.Args[0].Socket
	if sock.RemotePort == 0 {
		t.endRefused(sock, event.Time)
		return
	}
	if remote, err := netip.ParseAddr(sock.RemoteAddress); err == nil && remote.Unmap().IsLoopback() {
		return
	}
	key := endpoints{sock.LocalAddress, sock.LocalPort, sock.RemoteAddress, sock.RemotePort}
	if event.Kprobe.Function == "tcp_connect" {
		t.connect(key, event, now)
		return
	}
	c, known := t.open[key]
	if !known {
		if event.Kprobe.Function == "tcp_close" {
			t.Unseen++
		}
		return
	}
	c.touched = now
	if sock.connected() && !c.Connected {
		c.Connected, c.State, c.changed = true, StateOpen, true
	}
	switch event.Kprobe.Function {
	case "tcp_sendmsg":
		if len(event.Kprobe.Args) > 1 && event.Kprobe.Args[1].Int != nil {
			c.BytesSent += *event.Kprobe.Args[1].Int
			c.changed = true
		}
	case "tcp_close":
		c.EndedAt = &event.Time
		t.close(key)
	}
}

// endRefused handles a socket without a peer. The kernel clears the ports of a refused connection
// before it closes it, so only the cookie still names it. A listening socket matches nothing.
func (t *Tracker) endRefused(sock socket, at time.Time) {
	if sock.Cookie == "" {
		return
	}
	for key, c := range t.open {
		if c.cookie == sock.Cookie && c.RemoteAddress == sock.RemoteAddress {
			c.EndedAt = &at
			t.close(key)
			return
		}
	}
}

func (t *Tracker) connect(key endpoints, event kernelEvent, now time.Time) {
	if _, reused := t.open[key]; reused {
		t.close(key)
	}
	if len(t.open) >= maxTracked {
		t.Untracked++
		return
	}
	from := event.Kprobe.Process
	c := &tracked{
		Connection: Connection{
			ID:            connectionID(t.node, key, event.Time),
			Role:          RoleDirect,
			Binary:        from.Binary,
			LocalAddress:  key.localAddress,
			LocalPort:     key.localPort,
			RemoteAddress: key.remoteAddress,
			RemotePort:    key.remotePort,
			State:         StateConnecting,
			StartedAt:     event.Time,
		},
		cookie:  event.Kprobe.Args[0].Socket.Cookie,
		changed: true,
		due:     now.Add(firstReportAfter),
		touched: now,
	}
	if from.Binary == t.boxBinary {
		c.Role = RoleBox
	}
	if from.Pod != nil {
		c.ContainerPID = from.Pod.Container.PID
		c.Pod = &Pod{
			Namespace:   from.Pod.Namespace,
			Name:        from.Pod.Name,
			UID:         from.Pod.UID,
			Container:   from.Pod.Container.Name,
			ContainerID: from.Pod.Container.ID,
		}
	}
	t.open[key] = c
}

func (t *Tracker) close(key endpoints) {
	c := t.open[key]
	c.State = StateClosed
	t.closed = append(t.closed, c.Connection)
	delete(t.open, key)
}

// Report returns the connections that closed, and the open ones that changed and are due.
func (t *Tracker) Report(now time.Time) []Connection {
	for key, c := range t.open {
		idle := now.Sub(c.touched)
		if idle > idleTimeout || !c.Connected && idle > connectTimeout {
			t.close(key)
		}
	}
	report := t.closed
	t.closed = nil
	for _, c := range t.open {
		if c.changed && !now.Before(c.due) {
			report = append(report, c.Connection)
			c.changed, c.due = false, now.Add(t.reportEvery)
		}
	}
	slices.SortFunc(report, func(a, b Connection) int { return a.StartedAt.Compare(b.StartedAt) })
	return report
}

// connectionID is the same after a restart, so that a receiver can drop a repeated record.
func connectionID(node string, key endpoints, at time.Time) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%v|%d", node, key, at.UnixNano()))
	return hex.EncodeToString(sum[:16])
}
