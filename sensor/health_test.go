package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTetragonMetrics(t *testing.T) {
	metrics, err := parseTetragonMetrics(strings.NewReader(strings.Join([]string{
		`# HELP tetragon_tracingpolicy_loaded The number of loaded tracing policy by state.`,
		`tetragon_tracingpolicy_loaded{state="enabled"} 2`,
		`tetragon_tracingpolicy_loaded{state="load_error"} 5`,
		`tetragon_missed_link_probes_total{attach="tcp_close",policy="box-connections"} 3`,
		`tetragon_events_exported_total 9`,
		`tetragon_observer_ringbuf_events_lost_total 4`,
		`tetragon_events_total{event_type="PROCESS_KPROBE",pod="lost-dropped-missed"} 900`,
	}, "\n")))
	require.NoError(t, err)
	assert.Equal(t, tetragonMetrics{policies: 2, lost: 7, exported: 9}, metrics)
}

func TestDiagnose(t *testing.T) {
	active := tetragonMetrics{policies: 1}
	assert.Equal(t, []string{}, diagnose(Health{}, Health{}, os.ErrNotExist, nil, active), "a node with no events yet")
	assert.Equal(t, []string{}, diagnose(Health{EventsLost: 7}, Health{EventsLost: 7}, nil, nil, active), "an old loss")
	assert.Equal(t, []string{
		"The sensor cannot read Tetragon's event file.",
		"Tetragon has no active policy.",
		"Tetragon lost events.",
		"The sensor could not read some events.",
		"The sensor dropped records.",
	}, diagnose(Health{}, Health{EventsLost: 1, EventsUnreadable: 1, RecordsDropped: 1}, os.ErrNotExist, nil, tetragonMetrics{exported: 1}))
	assert.Equal(t, []string{"Tetragon does not answer."}, diagnose(Health{}, Health{}, nil, errors.New("refused"), tetragonMetrics{}))
}
