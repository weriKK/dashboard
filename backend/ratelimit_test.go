package backend

import (
	"io"
	"net/http"
	"net/http/httptest"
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
