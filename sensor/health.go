package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Health says how far the connection records can be trusted. Counters grow from the sensor's start.
type Health struct {
	At                time.Time `json:"at"`
	Healthy           bool      `json:"healthy"`
	Problems          []string  `json:"problems"`
	EventsRead        int64     `json:"events_read"`
	EventsUnreadable  int64     `json:"events_unreadable"`
	EventsLost        int64     `json:"events_lost"`
	ConnectionsOpen   int       `json:"connections_open"`
	ConnectionsUnseen int64     `json:"connections_unseen"`
	RecordsDropped    int64     `json:"records_dropped"`
}

// tetragonMetrics is what Tetragon says about itself.
type tetragonMetrics struct {
	policies int64
	lost     int64
	exported int64
}

var (
	lostCounter   = regexp.MustCompile(`^tetragon_\w*(?:missed|lost|dropped)\w*(?:\{.*\})? (\S+)$`)
	enabledPolicy = regexp.MustCompile(`^tetragon_tracingpolicy_loaded\{state="enabled"\} (\S+)$`)
	exportedCount = regexp.MustCompile(`^tetragon_events_exported_total (\S+)$`)
)

const metricsTimeout = 3 * time.Second

func readTetragonMetrics(ctx context.Context, url string) (tetragonMetrics, error) {
	ctx, cancel := context.WithTimeout(ctx, metricsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return tetragonMetrics{}, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return tetragonMetrics{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return tetragonMetrics{}, fmt.Errorf("status %d", response.StatusCode)
	}
	return parseTetragonMetrics(response.Body)
}

func parseTetragonMetrics(body io.Reader) (tetragonMetrics, error) {
	var metrics tetragonMetrics
	scanner := bufio.NewScanner(body)
	for scanner.Scan() {
		if !strings.HasPrefix(scanner.Text(), "tetragon_") {
			continue
		}
		if match := lostCounter.FindStringSubmatch(scanner.Text()); match != nil {
			metrics.lost += count(match[1])
		}
		if match := enabledPolicy.FindStringSubmatch(scanner.Text()); match != nil {
			metrics.policies = count(match[1])
		}
		if match := exportedCount.FindStringSubmatch(scanner.Text()); match != nil {
			metrics.exported = count(match[1])
		}
	}
	return metrics, scanner.Err()
}

func count(text string) int64 {
	value, _ := strconv.ParseFloat(text, 64)
	return int64(value)
}

// diagnose compares two reports, because an old loss says nothing about the current records.
func diagnose(previous, current Health, fileError, metricsError error, tetragon tetragonMetrics) []string {
	problems := []string{}
	// Tetragon creates its file with the first event, so an idle node has none.
	idle := errors.Is(fileError, os.ErrNotExist) && metricsError == nil && tetragon.exported == 0
	if fileError != nil && !idle {
		problems = append(problems, "The sensor cannot read Tetragon's event file.")
	}
	if metricsError != nil {
		problems = append(problems, "Tetragon does not answer.")
	} else if tetragon.policies == 0 {
		problems = append(problems, "Tetragon has no active policy.")
	}
	if current.EventsLost > previous.EventsLost {
		problems = append(problems, "Tetragon lost events.")
	}
	if current.EventsUnreadable > previous.EventsUnreadable {
		problems = append(problems, "The sensor could not read some events.")
	}
	if current.RecordsDropped > previous.RecordsDropped {
		problems = append(problems, "The sensor dropped records.")
	}
	return problems
}
