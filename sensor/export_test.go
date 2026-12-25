package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func numbered(from, to int) []Record {
	var records []Record
	for i := from; i < to; i++ {
		records = append(records, Record{Connection: &Connection{ID: fmt.Sprint(i)}})
	}
	return records
}

func TestExporterRetriesUntilTheReceiverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []Record
		attempts := 0
		exporter := NewExporter(func(_ context.Context, records []Record) error {
			if attempts++; attempts <= 3 {
				return fmt.Errorf("down")
			}
			got = append(got, records...)
			return nil
		}, time.Second, 30*time.Second, func(error) {})
		ctx, stop := context.WithCancel(t.Context())
		go exporter.Run(ctx)
		exporter.Add(numbered(0, 2)...)
		time.Sleep(8 * time.Second)
		synctest.Wait()
		assert.Equal(t, numbered(0, 2), got)
		assert.Zero(t, exporter.Dropped())
		stop()
		synctest.Wait()
	})
}

func TestExporterDropsTheOldestWhenFull(t *testing.T) {
	var got []Record
	exporter := NewExporter(func(_ context.Context, records []Record) error {
		got = append(got, records...)
		return nil
	}, time.Second, time.Second, func(error) {})
	exporter.Add(numbered(0, maxQueued+3)...)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	exporter.Run(ctx)
	assert.Equal(t, numbered(3, maxQueued+3), got)
	assert.EqualValues(t, 3, exporter.Dropped())
}

func TestExporterCountsRefusedRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		exporter := NewExporter(func(context.Context, []Record) error {
			calls++
			return errRefused
		}, time.Second, time.Second, func(error) {})
		ctx, stop := context.WithCancel(t.Context())
		go exporter.Run(ctx)
		exporter.Add(numbered(0, 2)...)
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, 1, calls)
		assert.EqualValues(t, 2, exporter.Dropped())
		stop()
		synctest.Wait()
	})
}

func TestHubSinkTellsRetryableAnswersFromRefusals(t *testing.T) {
	for status, refused := range map[int]bool{503: false, 429: false, 408: false, 400: true, 413: true} {
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		err := toHub(hub.Client(), hub.URL, "node-1")(t.Context(), numbered(0, 1))
		require.Error(t, err)
		assert.Equal(t, refused, errors.Is(err, errRefused), status)
		hub.Close()
	}
}

func TestSinksWriteTheDocumentedFormat(t *testing.T) {
	pod := recordedPod
	records := []Record{
		{Connection: &Connection{
			ID: "c1", Pod: &pod, Role: RoleBox, Binary: boxBinary, ContainerPID: 12,
			LocalAddress: "10.244.0.6", LocalPort: 33878, RemoteAddress: server, RemotePort: 443,
			State: StateClosed, Connected: true, BytesSent: 449,
			StartedAt: at(t, "2026-12-25T10:12:11.814923708Z"), EndedAt: new(at(t, "2026-12-25T10:12:11.859897166Z")),
		}},
		{Health: &Health{At: at(t, "2026-12-25T10:12:30Z"), Problems: []string{"Tetragon lost events."}, EventsRead: 14, EventsLost: 2}},
	}
	var body []byte
	var header http.Header
	hub := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		header = r.Header
		body, _ = io.ReadAll(r.Body)
		assert.Equal(t, "POST /v1/logs", r.Method+" "+r.URL.Path)
	}))
	defer hub.Close()
	require.NoError(t, toHub(hub.Client(), hub.URL, "node-1")(t.Context(), records))
	assert.Equal(t, "application/json", header.Get("Content-Type"))
	golden(t, "testdata/otlp.json", body)

	var lines bytes.Buffer
	require.NoError(t, toLines(&lines, "node-1")(t.Context(), records))
	golden(t, "testdata/lines.jsonl", lines.Bytes())
}

func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	if os.Getenv("UPDATE") != "" {
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func TestRunSendsConnectionsAndHealth(t *testing.T) {
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `tetragon_tracingpolicy_loaded{state="enabled"} 1`)
	}))
	defer metrics.Close()
	type summary struct {
		Role    Role
		Bytes   int64
		Healthy bool
		Read    int64
	}
	var got []summary
	var count atomic.Int64
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx, settings{
			events: "testdata/events.jsonl", metrics: metrics.URL, node: "node-1", boxBinary: boxBinary,
			reportEvery: 10 * time.Second, healthEvery: time.Hour,
		}, func(_ context.Context, records []Record) error {
			for _, r := range records {
				if r.Health != nil {
					got = append(got, summary{Healthy: r.Health.Healthy, Read: r.Health.EventsRead})
				} else {
					got = append(got, summary{Role: r.Connection.Role, Bytes: r.Connection.BytesSent})
				}
			}
			count.Add(int64(len(records)))
			return nil
		})
	}()
	require.Eventually(t, func() bool { return count.Load() >= 4 }, 10*time.Second, 20*time.Millisecond)
	stop()
	<-done
	assert.Equal(t, []summary{
		{Role: RoleBox, Bytes: 449}, {Role: RoleBox}, {Role: RoleDirect, Bytes: 1795},
		{Healthy: true, Read: 14},
		{Role: RoleBox},
	}, got)
}
