package backend

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// ===== In-memory metrics registry =====
//
// All counters are process-local and reset on restart. The registry is
// deliberately dependency-free (no Prometheus) so the single-binary deploy
// stays simple; the admin console renders it via /api/admin/metrics.

// RouteStats tracks per-route request counters and latency.
type RouteStats struct {
	Count      int64 `json:"count"`
	Errors     int64 `json:"errors"`     // responses with status >= 500
	TotalNanos int64 `json:"totalNanos"` // sum of latencies
	MaxNanos   int64 `json:"maxNanos"`   // slowest observed latency
}

// AvgMillis returns the average latency in milliseconds (0 if no requests).
func (rs *RouteStats) AvgMillis() float64 {
	if rs.Count == 0 {
		return 0
	}
	return float64(rs.TotalNanos) / float64(rs.Count) / 1e6
}

// MaxMillis returns the slowest observed latency in milliseconds.
func (rs *RouteStats) MaxMillis() float64 {
	return float64(rs.MaxNanos) / 1e6
}

type metricsRegistry struct {
	mu     sync.Mutex
	routes map[string]*RouteStats

	feedFetches    atomic.Int64
	feedErrors     atomic.Int64
	itemsParsed    atomic.Int64
	clicksRecorded atomic.Int64
	clicksIgnored  atomic.Int64
	rateLimited    atomic.Int64
}

var metrics = &metricsRegistry{routes: make(map[string]*RouteStats)}

// recordRoute adds one observed request to a route's stats. Route names are
// low-cardinality (mux patterns), so the map never grows unboundedly.
func (m *metricsRegistry) recordRoute(route string, status int, dur time.Duration) {
	m.mu.Lock()
	rs, ok := m.routes[route]
	if !ok {
		rs = &RouteStats{}
		m.routes[route] = rs
	}
	rs.Count++
	rs.TotalNanos += int64(dur)
	if dur.Nanoseconds() > rs.MaxNanos {
		rs.MaxNanos = dur.Nanoseconds()
	}
	if status >= 500 {
		rs.Errors++
	}
	m.mu.Unlock()
}

// MetricsSnapshot is the JSON shape served by /api/admin/metrics.
type MetricsSnapshot struct {
	UptimeSeconds int64                `json:"uptimeSeconds"`
	Routes        []RouteMetric        `json:"routes"`
	Feeds         MetricsFeedCounters  `json:"feeds"`
	Clicks        MetricsClickCounters `json:"clicks"`
	RateLimited   int64                `json:"rateLimited"`
}

type RouteMetric struct {
	Route     string  `json:"route"`
	Count     int64   `json:"count"`
	Errors    int64   `json:"errors"`
	AvgMillis float64 `json:"avgMillis"`
	MaxMillis float64 `json:"maxMillis"`
}

type MetricsFeedCounters struct {
	Fetches       int64 `json:"fetches"`
	Errors        int64 `json:"errors"`
	ItemsParsed   int64 `json:"itemsParsed"`
	AvgItemsPerOk int64 `json:"avgItemsPerOk"`
}

type MetricsClickCounters struct {
	Recorded int64 `json:"recorded"`
	Ignored  int64 `json:"ignored"` // unsigned reports dropped by FeedbackGate
}

// Snapshot builds a consistent view of all counters.
func (m *metricsRegistry) Snapshot() MetricsSnapshot {
	m.mu.Lock()
	routes := make([]RouteMetric, 0, len(m.routes))
	for name, rs := range m.routes {
		routes = append(routes, RouteMetric{
			Route:     name,
			Count:     rs.Count,
			Errors:    rs.Errors,
			AvgMillis: rs.AvgMillis(),
			MaxMillis: rs.MaxMillis(),
		})
	}
	m.mu.Unlock()

	fetches := m.feedFetches.Load()
	feedErrs := m.feedErrors.Load()
	okFetches := fetches - feedErrs
	avgItems := int64(0)
	if okFetches > 0 {
		avgItems = m.itemsParsed.Load() / okFetches
	}

	return MetricsSnapshot{
		UptimeSeconds: int64(time.Since(serverStartTime).Seconds()),
		Routes:        routes,
		Feeds: MetricsFeedCounters{
			Fetches:       fetches,
			Errors:        feedErrs,
			ItemsParsed:   m.itemsParsed.Load(),
			AvgItemsPerOk: avgItems,
		},
		Clicks: MetricsClickCounters{
			Recorded: m.clicksRecorded.Load(),
			Ignored:  m.clicksIgnored.Load(),
		},
		RateLimited: m.rateLimited.Load(),
	}
}

// HandleMetrics serves the metrics snapshot to the admin console.
// Session-gated via adminWrap in main.go.
func HandleMetrics(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeAdminJSON(w, metrics.Snapshot())
}

// ===== Request logging + metrics middleware =====

// statusCapture wraps http.ResponseWriter to record the status code and
// body size for the observability middleware.
type statusCapture struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (sc *statusCapture) WriteHeader(code int) {
	sc.status = code
	sc.ResponseWriter.WriteHeader(code)
}

func (sc *statusCapture) Write(b []byte) (int, error) {
	if sc.status == 0 {
		sc.status = http.StatusOK
	}
	n, err := sc.ResponseWriter.Write(b)
	sc.bytes += n
	return n, err
}

// Flush forwards to the underlying writer when it supports flushing, so
// streaming handlers (SSE, chunked responses) keep working through the
// wrapper instead of silently losing the capability.
func (sc *statusCapture) Flush() {
	if f, ok := sc.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack forwards connection takeover (e.g. websockets) to the underlying
// writer when supported.
func (sc *statusCapture) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := sc.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("statusCapture: underlying writer does not support hijacking")
	}
	return h.Hijack()
}

// ReadFrom forwards large-body copies to the underlying writer when
// supported, preserving zero-copy sends; the byte count is still tracked
// for the log line since the copy bypasses Write.
func (sc *statusCapture) ReadFrom(r io.Reader) (int64, error) {
	rf, ok := sc.ResponseWriter.(io.ReaderFrom)
	if !ok {
		n, err := io.Copy(sc.ResponseWriter, r)
		sc.bytes += int(n)
		return n, err
	}
	n, err := rf.ReadFrom(r)
	sc.bytes += int(n)
	return n, err
}

// routeName returns a low-cardinality name for the request: the registered
// mux pattern when available (Go 1.22+ ServeMux sets r.Pattern), otherwise
// the raw path.
func routeName(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return r.URL.Path
}

// ObserveMiddleware logs one line per request (method, path, status,
// latency, client IP) and records per-route metrics. It skips the log line
// for /api/healthz (frequently polled liveness probes) but still counts it.
// Apply outermost so every response — including 404s — is observed.
func ObserveMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sc := &statusCapture{ResponseWriter: w}
		next.ServeHTTP(sc, r)
		dur := time.Since(start)

		route := routeName(r)
		metrics.recordRoute(route, sc.status, dur)

		if r.URL.Path != "/api/healthz" {
			log.Printf("%s %s -> %d %dB %s %s",
				r.Method, r.URL.Path, sc.status, sc.bytes, dur, GetClientIP(r))
		}
	})
}

// ===== Counter hooks used across the backend =====

// MetricsFeedFetch records the outcome of one feed fetch.
func MetricsFeedFetch(ok bool, itemCount int) {
	metrics.feedFetches.Add(1)
	if ok {
		metrics.itemsParsed.Add(int64(itemCount))
	} else {
		metrics.feedErrors.Add(1)
	}
}

// MetricsClick records a click feedback outcome: recorded (authenticated,
// persisted) or ignored (unsigned, dropped by FeedbackGate).
func MetricsClick(recorded bool) {
	if recorded {
		metrics.clicksRecorded.Add(1)
	} else {
		metrics.clicksIgnored.Add(1)
	}
}

// MetricsRateLimited records one rate-limit rejection.
func MetricsRateLimited() {
	metrics.rateLimited.Add(1)
}
