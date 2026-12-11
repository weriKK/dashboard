package backend

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

// setCfg installs a test Config for the duration of one test and restores
// the previous value afterwards, so tests never depend on the developer's
// config.yaml or leak into each other.
func setCfg(t *testing.T, cfg Config) {
	t.Helper()
	CfgMu.Lock()
	old := Cfg
	Cfg = cfg
	CfgMu.Unlock()
	t.Cleanup(func() {
		CfgMu.Lock()
		Cfg = old
		CfgMu.Unlock()
	})
}

// resetFeedCache replaces the global FeedCache and feedFetchMu with empty
// maps for the duration of one test.
func resetFeedCache(t *testing.T) {
	t.Helper()
	FeedCacheMu.Lock()
	old := FeedCache
	oldFetchMu := feedFetchMu
	FeedCache = make(map[string]*FeedCacheEntry)
	feedFetchMu = make(map[string]*sync.Mutex)
	FeedCacheMu.Unlock()
	t.Cleanup(func() {
		FeedCacheMu.Lock()
		FeedCache = old
		feedFetchMu = oldFetchMu
		FeedCacheMu.Unlock()
	})
}

// resetRateLimiter replaces the global rate limiter's client map so tests
// do not accumulate per-IP state across runs or leak into each other.
func resetRateLimiter(t *testing.T) {
	t.Helper()
	rateLimiter.mu.Lock()
	old := rateLimiter.clients
	rateLimiter.clients = make(map[string]*ClientRateLimit)
	rateLimiter.mu.Unlock()
	t.Cleanup(func() {
		rateLimiter.mu.Lock()
		rateLimiter.clients = old
		rateLimiter.mu.Unlock()
	})
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// everything fn printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, r)
		done <- buf.String()
	}()
	fn()
	w.Close()
	os.Stdout = orig
	return <-done
}

func TestFeedCacheKey(t *testing.T) {
	if got := feedCacheKey("tech", "HN"); got != "tech:HN" {
		t.Errorf("feedCacheKey(tech, HN) = %q, want %q", got, "tech:HN")
	}
	// Key order is (category, source); swapping must produce a different key.
	if feedCacheKey("tech", "HN") == feedCacheKey("HN", "tech") {
		t.Error("feedCacheKey must be order-sensitive")
	}
}

func TestNewCacheEntryUsesCfgInterval(t *testing.T) {
	setCfg(t, Config{Refresh: RefreshConfig{IntervalMinutes: 7}})
	// A source without an override falls back to the global interval.
	entry := newCacheEntry(FeedSource{Name: "Global", URL: "http://example.invalid/feed"})
	if entry.Interval != 7*time.Minute {
		t.Errorf("Interval = %v, want %v", entry.Interval, 7*time.Minute)
	}
	if entry.Items == nil || len(entry.Items) != 0 {
		t.Errorf("Items = %v, want empty non-nil slice", entry.Items)
	}
	if time.Since(entry.NextRefresh) > time.Minute {
		t.Errorf("NextRefresh = %v, want approximately now", entry.NextRefresh)
	}
}

func TestRequireMethod(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if !requireMethod(rec, req, http.MethodGet) {
		t.Error("requireMethod should return true for matching method")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 (no write on success)", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, want empty on success", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/", nil)
	if requireMethod(rec, req, http.MethodPost) {
		t.Error("requireMethod should return false for mismatched method")
	}
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
	if got := rec.Body.String(); got != "Method not allowed\n" {
		t.Errorf("body = %q, want %q", got, "Method not allowed\n")
	}
}

func TestWriteAuthJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAuthJSON(rec, http.StatusUnauthorized, map[string]string{"error": "nope"})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["error"] != "nope" {
		t.Errorf("body = %v, want error=nope", body)
	}
}

func TestWriteAdminJSONSetsNoStore(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAdminJSON(rec, map[string]string{"status": "ok"})
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

func TestCidrKey(t *testing.T) {
	// Same /8 block must produce the same key.
	a := cidrKey("10.1.2.3")
	b := cidrKey("10.255.254.99")
	if a != b {
		t.Errorf("cidrKey mismatch within same /8: %q vs %q", a, b)
	}
	if a != "10.0.0.0/8" {
		t.Errorf("cidrKey = %q, want 10.0.0.0/8", a)
	}
	// Different /8 block must produce a different key.
	if cidrKey("11.1.1.1") == a {
		t.Error("cidrKey collision across different /8 blocks")
	}
	// X-Forwarded-For lists: first entry wins.
	if cidrKey("192.168.0.1, 10.0.0.1") != cidrKey("192.168.5.5") {
		t.Error("cidrKey should use the first XFF entry")
	}
	// Unparseable input collapses to a shared bucket.
	if cidrKey("not-an-ip") != "unknown" || cidrKey("") != "unknown" {
		t.Error("cidrKey should return unknown for unparseable input")
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("abc", 10); got != "abc" {
		t.Errorf("truncate short string = %q, want unchanged", got)
	}
	if got := truncate("abcdef", 3); got != "abc" {
		t.Errorf("truncate = %q, want %q", got, "abc")
	}
}

func TestClickFeedbackJSONTags(t *testing.T) {
	var fb ClickFeedback
	payload := `{"itemTitle":"T","itemLink":"L","source":"S","category":"C"}`
	if err := json.Unmarshal([]byte(payload), &fb); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if fb.ItemTitle != "T" || fb.ItemLink != "L" || fb.Source != "S" || fb.Category != "C" {
		t.Errorf("decoded %+v, want T/L/S/C", fb)
	}
	if !fb.Timestamp.IsZero() {
		t.Error("Timestamp should be zero when absent from payload")
	}
}

func TestGetClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	req.Header.Set("X-Real-IP", "3.3.3.3")
	req.RemoteAddr = "9.9.9.9:1234"
	if got := GetClientIP(req); got != "1.1.1.1, 2.2.2.2" {
		t.Errorf("GetClientIP = %q, want XFF", got)
	}

	// A proxy that forwards a literal placeholder must not poison the result.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-For", "{remote_ip}")
	req.Header.Set("X-Real-IP", "3.3.3.3")
	req.RemoteAddr = "9.9.9.9:1234"
	if got := GetClientIP(req); got != "3.3.3.3" {
		t.Errorf("GetClientIP with placeholder XFF = %q, want X-Real-IP fallback", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Real-IP", "3.3.3.3")
	if got := GetClientIP(req); got != "3.3.3.3" {
		t.Errorf("GetClientIP = %q, want X-Real-IP", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "9.9.9.9:1234"
	if got := GetClientIP(req); got != "9.9.9.9:1234" {
		t.Errorf("GetClientIP = %q, want RemoteAddr", got)
	}
}
