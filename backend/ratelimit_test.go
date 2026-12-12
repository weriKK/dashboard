package backend

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIsAllowedInWindow(t *testing.T) {
	resetRateLimiter(t)
	rl := &RateLimiter{clients: make(map[string]*ClientRateLimit)}

	for i := 0; i < 3; i++ {
		if !rl.IsAllowedInWindow("k", 3, time.Minute) {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if rl.IsAllowedInWindow("k", 3, time.Minute) {
		t.Error("4th request should be rate limited")
	}
	// A different key has its own budget.
	if !rl.IsAllowedInWindow("other", 3, time.Minute) {
		t.Error("different key should have its own budget")
	}

	// Requests outside the window fall off; use a tiny window and sleep
	// past it (fast, no network).
	rl2 := &RateLimiter{clients: make(map[string]*ClientRateLimit)}
	if !rl2.IsAllowedInWindow("x", 1, 10*time.Millisecond) {
		t.Fatal("first request should be allowed")
	}
	if rl2.IsAllowedInWindow("x", 1, 10*time.Millisecond) {
		t.Fatal("second request should be limited")
	}
	time.Sleep(20 * time.Millisecond)
	if !rl2.IsAllowedInWindow("x", 1, 10*time.Millisecond) {
		t.Error("request after window expiry should be allowed")
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	resetRateLimiter(t)
	handler := RateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), 2)

	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "203.0.113.7:5555"
		return r
	}

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newReq())
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i+1, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq())
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429", rec.Code)
	}
	if ra := rec.Header().Get("Retry-After"); ra != "60" {
		t.Errorf("Retry-After = %q, want 60", ra)
	}

	// A different IP is unaffected.
	rec = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "198.51.100.1:5555"
	handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("different IP: status = %d, want 200", rec.Code)
	}
}

// TestRetryAfterMatchesWindow keeps the rate-limit contract consistent:
// the middleware's Retry-After header must equal the sliding window the
// limiter actually measures over (1 minute, matching the documented
// per-minute request budgets).
func TestRetryAfterMatchesWindow(t *testing.T) {
	resetRateLimiter(t)

	if maxRateLimitWindow != time.Minute {
		t.Errorf("maxRateLimitWindow = %v, want 1 minute", maxRateLimitWindow)
	}

	handler := RateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), 1)
	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "203.0.113.9:5555"
		return r
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq())
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", rec.Code)
	}
	want := strconv.Itoa(int(maxRateLimitWindow.Seconds()))
	if ra := rec.Header().Get("Retry-After"); ra != want {
		t.Errorf("Retry-After = %q, want %q", ra, want)
	}
}

func TestNormalizeRateLimitKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"1.1.1.1", "1.1.1.1"},
		{"1.1.1.1, 2.2.2.2", "1.1.1.1"},
		{"  203.0.113.5 , 198.51.100.9", "203.0.113.5"},
		{"9.9.9.9:1234", "9.9.9.9"},
		{"[2001:db8::1]:443", "2001:db8::1"},
		{"2001:db8::1", "2001:db8::1"},
		{"", ""},
	}
	for _, c := range cases {
		if got := normalizeRateLimitKey(c.in); got != c.want {
			t.Errorf("normalizeRateLimitKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRateLimitMiddlewareKeyNormalization(t *testing.T) {
	resetRateLimiter(t)
	handler := RateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), 1)

	// Same first XFF hop with different downstream hops shares one budget.
	xffReq := func(xff string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Forwarded-For", xff)
		r.RemoteAddr = "10.0.0.1:40000"
		return r
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, xffReq("203.0.113.5, 198.18.0.1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first request: status = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, xffReq("203.0.113.5, 198.18.0.2"))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("same first XFF hop: status = %d, want 429", rec.Code)
	}

	// RemoteAddr port is stripped: same IP on different ports shares budget.
	portReq := func(addr string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		return r
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, portReq("192.0.2.7:5000"))
	if rec.Code != http.StatusOK {
		t.Fatalf("new IP first request: status = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, portReq("192.0.2.7:6000"))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("same IP different port: status = %d, want 429", rec.Code)
	}
}

func TestRateLimiterEvictsIdleEntries(t *testing.T) {
	rl := &RateLimiter{clients: make(map[string]*ClientRateLimit)}
	stale := time.Now().Add(-maxRateLimitWindow - time.Minute)
	rl.clients["stale"] = &ClientRateLimit{
		requests:  []time.Time{stale},
		lastCheck: stale,
	}
	rl.clients["fresh"] = &ClientRateLimit{
		requests:  []time.Time{time.Now()},
		lastCheck: time.Now(),
	}

	if !rl.IsAllowedInWindow("fresh", 5, time.Minute) {
		t.Fatal("fresh key should be allowed")
	}
	if _, ok := rl.clients["stale"]; ok {
		t.Error("entry idle past maxRateLimitWindow should be evicted")
	}
	if _, ok := rl.clients["fresh"]; !ok {
		t.Error("recently used entry should remain")
	}
}

func TestRateLimiterLastCheckUpdatesOnEveryHit(t *testing.T) {
	resetRateLimiter(t)
	rl := &RateLimiter{clients: make(map[string]*ClientRateLimit)}
	now := time.Now()
	// Backdate within maxRateLimitWindow so the lazy sweep keeps the entry.
	rL := &ClientRateLimit{requests: []time.Time{now}, lastCheck: now.Add(-maxRateLimitWindow / 2)}
	rl.clients["k"] = rL

	// A denied request still touches the entry and must refresh lastCheck.
	if rl.IsAllowedInWindow("k", 1, time.Minute) {
		t.Fatal("existing request should exhaust the limit")
	}
	if rl.clients["k"].lastCheck.Before(now) {
		t.Errorf("lastCheck = %v, want refreshed to now after denied hit", rl.clients["k"].lastCheck)
	}

	// An allowed request also refreshes lastCheck.
	rl.clients["j"] = &ClientRateLimit{requests: []time.Time{}, lastCheck: now.Add(-maxRateLimitWindow / 2)}
	if !rl.IsAllowedInWindow("j", 5, time.Minute) {
		t.Fatal("empty entry should be allowed")
	}
	if rl.clients["j"].lastCheck.Before(now) {
		t.Errorf("lastCheck = %v, want refreshed to now after allowed hit", rl.clients["j"].lastCheck)
	}
}

func TestMaxBodySizeMiddleware(t *testing.T) {
	var gotBody []byte
	handler := MaxBodySizeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}), 4)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("abc")))
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if string(gotBody) != "abc" {
		t.Errorf("body = %q, want abc", gotBody)
	}
}
