package backend

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// flushCounter is a ResponseWriter that records Flush calls.
type flushCounter struct {
	http.ResponseWriter
	flushed int
}

func (f *flushCounter) Flush() { f.flushed++ }

// hijackable is a ResponseWriter that supports connection takeover.
type hijackable struct {
	http.ResponseWriter
}

func (h *hijackable) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c1, c2 := net.Pipe()
	defer c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

// resetMetrics clears the global registry between tests.
func resetMetrics(t *testing.T) {
	t.Helper()
	metrics.mu.Lock()
	metrics.routes = make(map[string]*RouteStats)
	metrics.mu.Unlock()
	metrics.feedFetches.Store(0)
	metrics.feedErrors.Store(0)
	metrics.itemsParsed.Store(0)
	metrics.clicksRecorded.Store(0)
	metrics.clicksIgnored.Store(0)
	metrics.rateLimited.Store(0)
}

func TestObserveMiddlewareRecordsRouteStats(t *testing.T) {
	resetMetrics(t)

	h := ObserveMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.Pattern = "/api/test" // what ServeMux sets for registered patterns
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	snap := metrics.Snapshot()
	if len(snap.Routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(snap.Routes))
	}
	rs := snap.Routes[0]
	if rs.Route != "/api/test" || rs.Count != 1 || rs.Errors != 1 {
		t.Fatalf("unexpected route stats: %+v", rs)
	}
}

func TestObserveMiddlewareNoErrorFor2xx(t *testing.T) {
	resetMetrics(t)

	h := ObserveMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/ok", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	rs := metrics.Snapshot().Routes[0]
	if rs.Errors != 0 {
		t.Fatalf("2xx should not count as error, got %d", rs.Errors)
	}
}

func TestCounterHooks(t *testing.T) {
	resetMetrics(t)

	MetricsFeedFetch(true, 10)
	MetricsFeedFetch(false, 0)
	MetricsClick(true)
	MetricsClick(false)
	MetricsRateLimited()

	snap := metrics.Snapshot()
	if snap.Feeds.Fetches != 2 || snap.Feeds.Errors != 1 || snap.Feeds.ItemsParsed != 10 {
		t.Fatalf("unexpected feed counters: %+v", snap.Feeds)
	}
	if snap.Feeds.AvgItemsPerOk != 10 {
		t.Fatalf("expected avg 10 items per ok fetch, got %d", snap.Feeds.AvgItemsPerOk)
	}
	if snap.Clicks.Recorded != 1 || snap.Clicks.Ignored != 1 {
		t.Fatalf("unexpected click counters: %+v", snap.Clicks)
	}
	if snap.RateLimited != 1 {
		t.Fatalf("expected 1 rate-limit hit, got %d", snap.RateLimited)
	}
}

func TestHandleMetricsServesSnapshot(t *testing.T) {
	resetMetrics(t)
	MetricsClick(true)

	rec := httptest.NewRecorder()
	HandleMetrics(rec, httptest.NewRequest(http.MethodGet, "/api/admin/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var snap MetricsSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if snap.Clicks.Recorded != 1 {
		t.Fatalf("snapshot missing click counter: %+v", snap.Clicks)
	}
}

func TestStatusCaptureForwardsFlush(t *testing.T) {
	inner := &flushCounter{ResponseWriter: httptest.NewRecorder()}
	sc := &statusCapture{ResponseWriter: inner}

	f, ok := http.ResponseWriter(sc).(http.Flusher)
	if !ok {
		t.Fatal("statusCapture should implement http.Flusher")
	}
	f.Flush()
	if inner.flushed != 1 {
		t.Fatalf("expected 1 forwarded flush, got %d", inner.flushed)
	}
}

func TestStatusCaptureForwardsHijack(t *testing.T) {
	sc := &statusCapture{ResponseWriter: &hijackable{}}

	h, ok := http.ResponseWriter(sc).(http.Hijacker)
	if !ok {
		t.Fatal("statusCapture should implement http.Hijacker")
	}
	conn, _, err := h.Hijack()
	if err != nil {
		t.Fatalf("Hijack: %v", err)
	}
	if conn == nil {
		t.Fatal("expected a hijacked connection")
	}
	conn.Close()
}

func TestStatusCaptureReadFromCountsBytes(t *testing.T) {
	rec := httptest.NewRecorder()
	sc := &statusCapture{ResponseWriter: rec}

	n, err := sc.ReadFrom(strings.NewReader("hello world"))
	if err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	if n != 11 {
		t.Fatalf("expected 11 bytes read, got %d", n)
	}
	if sc.bytes != 11 {
		t.Fatalf("expected 11 bytes counted, got %d", sc.bytes)
	}
	if rec.Body.String() != "hello world" {
		t.Fatalf("unexpected body: %q", rec.Body.String())
	}
}

func TestHandleMetricsRejectsNonGet(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleMetrics(rec, httptest.NewRequest(http.MethodPost, "/api/admin/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}
