package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	maxQueued    = 20_000
	maxBatch     = 500
	sendTimeout  = 10 * time.Second
	finalTimeout = 5 * time.Second
)

// Record holds either a connection or a health report.
type Record struct {
	Connection *Connection
	Health     *Health
}

type sink func(ctx context.Context, records []Record) error

var errRefused = errors.New("the receiver refused the records")

// Exporter keeps records while the receiver is away, and drops the oldest ones when it is full.
type Exporter struct {
	send      sink
	firstWait time.Duration
	maxWait   time.Duration
	report    func(error)

	mu      sync.Mutex
	queue   []Record
	dropped int64
	wake    chan struct{}
}

func NewExporter(send sink, firstWait, maxWait time.Duration, report func(error)) *Exporter {
	return &Exporter{send: send, firstWait: firstWait, maxWait: maxWait, report: report, wake: make(chan struct{}, 1)}
}

func (e *Exporter) Add(records ...Record) {
	if len(records) == 0 {
		return
	}
	e.mu.Lock()
	e.queue = append(e.queue, records...)
	if extra := len(e.queue) - maxQueued; extra > 0 {
		e.queue = e.queue[extra:]
		e.dropped += int64(extra)
	}
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Exporter) Dropped() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dropped
}

func (e *Exporter) take() []Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	batch := e.queue[:min(len(e.queue), maxBatch)]
	e.queue = e.queue[len(batch):]
	return batch
}

// Run sends until ctx ends, and then tries once to send what is left.
func (e *Exporter) Run(ctx context.Context) {
	for ctx.Err() == nil {
		batch := e.take()
		if len(batch) == 0 {
			select {
			case <-ctx.Done():
			case <-e.wake:
			}
			continue
		}
		if !e.deliver(ctx, batch) {
			e.finish(batch)
			return
		}
	}
	e.finish(nil)
}

// deliver returns false if ctx ended before the receiver answered.
func (e *Exporter) deliver(ctx context.Context, batch []Record) bool {
	for wait := e.firstWait; ; wait = min(2*wait, e.maxWait) {
		err := e.send(ctx, batch)
		if err == nil {
			return true
		}
		e.report(err)
		if errors.Is(err, errRefused) {
			e.lose(batch)
			return true
		}
		if !pause(ctx, wait) {
			return false
		}
	}
}

func (e *Exporter) finish(batch []Record) {
	ctx, cancel := context.WithTimeout(context.Background(), finalTimeout)
	defer cancel()
	if len(batch) == 0 {
		batch = e.take()
	}
	for ; len(batch) > 0; batch = e.take() {
		if err := e.send(ctx, batch); err != nil {
			e.report(err)
			e.lose(batch)
			return
		}
	}
}

func (e *Exporter) lose(batch []Record) {
	e.mu.Lock()
	e.dropped += int64(len(batch))
	e.mu.Unlock()
}

// toLines writes one JSON object per line, for use without a hub.
func toLines(out io.Writer, node string) sink {
	type line struct {
		Type string `json:"type"`
		Node string `json:"node"`
		*Connection
		*Health
	}
	return func(_ context.Context, records []Record) error {
		encoder := json.NewEncoder(out)
		for _, record := range records {
			kind := "connection"
			if record.Health != nil {
				kind = "health"
			}
			if err := encoder.Encode(line{kind, node, record.Connection, record.Health}); err != nil {
				return err
			}
		}
		return nil
	}
}

// toHub posts OTLP logs. The hub address is the base, as in OTEL_EXPORTER_OTLP_ENDPOINT.
func toHub(client *http.Client, address, node string) sink {
	return func(ctx context.Context, records []Record) error {
		body, err := json.Marshal(logsRequest(node, records))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address+"/v1/logs", bytes.NewReader(body))
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
		switch code := response.StatusCode; {
		case code < 300:
			return nil
		case code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500:
			return fmt.Errorf("the receiver answered with status %d", code)
		default:
			return fmt.Errorf("%w: status %d", errRefused, code)
		}
	}
}
