// Package metrics exposes lightweight process counters in the Prometheus text
// exposition format without pulling in a client library. The API server feeds
// request metrics; the cleanup worker feeds sweep metrics, so a worker that
// stopped sweeping or keeps failing is visible from its own endpoint.
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// contentType is the Prometheus text exposition media type.
const contentType = "text/plain; version=0.0.4; charset=utf-8"

// Registry collects request and cleanup counters. It is safe for concurrent
// use. Writes are serialized with a mutex because the update rates are low and
// a fixed counter set is worth more than lock-free bookkeeping.
type Registry struct {
	mu sync.Mutex

	requests map[requestKey]*requestStats
	inFlight int64

	sweeps       uint64
	failures     uint64
	lastDuration float64
	lastAttempt  time.Time
	lastSuccess  time.Time
	changes      map[string]uint64
}

type requestKey struct {
	method string
	route  string
	status int
}

type requestStats struct {
	count   uint64
	seconds float64
}

// New creates an empty registry.
func New() *Registry {
	return &Registry{
		requests: make(map[requestKey]*requestStats),
		changes:  make(map[string]uint64),
	}
}

// RequestStarted records that a request began.
func (r *Registry) RequestStarted() {
	atomic.AddInt64(&r.inFlight, 1)
}

// RequestFinished records that a request completed.
func (r *Registry) RequestFinished() {
	atomic.AddInt64(&r.inFlight, -1)
}

// ObserveRequest records one completed request. route must be the matched route
// pattern rather than the raw path so the label set stays bounded.
func (r *Registry) ObserveRequest(method, route string, status int, duration time.Duration) {
	if r == nil {
		return
	}
	key := requestKey{method: method, route: route, status: status}

	r.mu.Lock()
	defer r.mu.Unlock()

	stats, ok := r.requests[key]
	if !ok {
		stats = &requestStats{}
		r.requests[key] = stats
	}
	stats.count++
	stats.seconds += duration.Seconds()
}

// ObserveSweep records one cleanup sweep. changed maps a sweep name to the
// number of rows or objects it changed, which the worker derives from its
// Stats. A failed sweep still counts as an attempt and leaves the last-success
// timestamp untouched so a stalled worker is visible.
func (r *Registry) ObserveSweep(duration time.Duration, err error, changed map[string]int) {
	if r == nil {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now().UTC()
	r.sweeps++
	r.lastAttempt = now
	r.lastDuration = duration.Seconds()
	if err != nil {
		r.failures++
	} else {
		r.lastSuccess = now
	}
	for name, count := range changed {
		if count <= 0 {
			continue
		}
		r.changes[name] += uint64(count)
	}
}

// Handler serves the registry as Prometheus text.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		_ = r.Render(w)
	})
}

// Render writes the current metrics in Prometheus text exposition format.
func (r *Registry) Render(w io.Writer) error {
	if r == nil {
		return nil
	}

	type requestRow struct {
		key   requestKey
		stats requestStats
	}

	r.mu.Lock()
	rows := make([]requestRow, 0, len(r.requests))
	for key, stats := range r.requests {
		rows = append(rows, requestRow{key: key, stats: *stats})
	}
	sweeps, failures := r.sweeps, r.failures
	lastDuration := r.lastDuration
	lastAttempt, lastSuccess := r.lastAttempt, r.lastSuccess
	changes := make(map[string]uint64, len(r.changes))
	for name, count := range r.changes {
		changes[name] = count
	}
	r.mu.Unlock()

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].key.method != rows[j].key.method {
			return rows[i].key.method < rows[j].key.method
		}
		if rows[i].key.route != rows[j].key.route {
			return rows[i].key.route < rows[j].key.route
		}
		return rows[i].key.status < rows[j].key.status
	})

	var b strings.Builder

	writeHelp(&b, "clyp_http_requests_in_flight", "gauge", "Requests currently being served.")
	fmt.Fprintf(&b, "clyp_http_requests_in_flight %d\n", atomic.LoadInt64(&r.inFlight))

	writeHelp(&b, "clyp_http_requests_total", "counter", "HTTP requests served, by method, matched route, and status.")
	for _, row := range rows {
		fmt.Fprintf(&b, "clyp_http_requests_total%s %d\n", requestLabels(row.key), row.stats.count)
	}

	writeHelp(&b, "clyp_http_request_duration_seconds", "summary", "Time spent serving HTTP requests, by method, matched route, and status.")
	for _, row := range rows {
		labels := requestLabels(row.key)
		fmt.Fprintf(&b, "clyp_http_request_duration_seconds_sum%s %s\n", labels, formatFloat(row.stats.seconds))
		fmt.Fprintf(&b, "clyp_http_request_duration_seconds_count%s %d\n", labels, row.stats.count)
	}

	writeHelp(&b, "clyp_cleanup_sweeps_total", "counter", "Cleanup sweeps started, successful or not.")
	fmt.Fprintf(&b, "clyp_cleanup_sweeps_total %d\n", sweeps)

	writeHelp(&b, "clyp_cleanup_sweep_failures_total", "counter", "Cleanup sweeps that returned an error.")
	fmt.Fprintf(&b, "clyp_cleanup_sweep_failures_total %d\n", failures)

	writeHelp(&b, "clyp_cleanup_last_sweep_timestamp_seconds", "gauge", "Unix time of the most recent cleanup sweep attempt, or 0 if none has run.")
	fmt.Fprintf(&b, "clyp_cleanup_last_sweep_timestamp_seconds %s\n", formatUnix(lastAttempt))

	writeHelp(&b, "clyp_cleanup_last_success_timestamp_seconds", "gauge", "Unix time of the most recent cleanup sweep that completed without error, or 0 if none has succeeded.")
	fmt.Fprintf(&b, "clyp_cleanup_last_success_timestamp_seconds %s\n", formatUnix(lastSuccess))

	writeHelp(&b, "clyp_cleanup_last_sweep_duration_seconds", "gauge", "Duration of the most recent cleanup sweep.")
	fmt.Fprintf(&b, "clyp_cleanup_last_sweep_duration_seconds %s\n", formatFloat(lastDuration))

	writeHelp(&b, "clyp_cleanup_changes_total", "counter", "Rows or objects changed by cleanup sweeps, by sweep.")
	names := make([]string, 0, len(changes))
	for name := range changes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "clyp_cleanup_changes_total{sweep=\"%s\"} %d\n", escape(name), changes[name])
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func writeHelp(b *strings.Builder, name, kind, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s %s\n", name, kind)
}

func requestLabels(key requestKey) string {
	return fmt.Sprintf("{method=\"%s\",route=\"%s\",status=\"%s\"}",
		escape(key.method), escape(key.route), strconv.Itoa(key.status))
}

// escape protects label values: a route pattern or method never contains a
// quote today, but metric output must not be injectable by request data.
func escape(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return value
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func formatUnix(at time.Time) string {
	if at.IsZero() {
		return "0"
	}
	return strconv.FormatInt(at.Unix(), 10)
}
