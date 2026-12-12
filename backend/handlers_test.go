package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandleHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleHealthz(rec, httptest.NewRequest(http.MethodGet, "/api/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("body = %v, want status=ok", body)
	}
}

func TestSecurityHeadersMiddleware(t *testing.T) {
	handler := SecurityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Errorf("Referrer-Policy = %q, want same-origin", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}

	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("Content-Security-Policy header missing")
	}
	// script-src must be exactly 'self' (no 'unsafe-inline') even though
	// style-src keeps 'unsafe-inline'.
	var scriptSrc string
	for _, directive := range strings.Split(csp, ";") {
		directive = strings.TrimSpace(directive)
		if strings.HasPrefix(directive, "script-src") {
			scriptSrc = directive
		}
	}
	if scriptSrc != "script-src 'self'" {
		t.Errorf("script-src directive = %q, want %q", scriptSrc, "script-src 'self'")
	}
	if strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self' 'unsafe-inline'") {
		t.Error("script-src must not contain 'unsafe-inline'")
	}
	// Web fonts: styles.css @imports fonts.googleapis.com and the font
	// files live on fonts.gstatic.com, so both must be allowed.
	cspHeader := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(cspHeader, "style-src 'self' 'unsafe-inline' https://fonts.googleapis.com") {
		t.Errorf("style-src must allow fonts.googleapis.com, got %q", cspHeader)
	}
	if !strings.Contains(cspHeader, "font-src 'self' https://fonts.gstatic.com") {
		t.Errorf("font-src must allow fonts.gstatic.com, got %q", cspHeader)
	}
}

// seedDashboardConfig installs a minimal in-memory feed config plus one
// cached feed with a single item, isolated from the developer's real
// config.yaml and data/ directory.
func seedDashboardConfig(t *testing.T) {
	t.Helper()
	setCfg(t, Config{
		Feeds: []FeedCategory{{
			Category: "tech",
			Color:    "#123456",
			Sources: []FeedSource{{
				Name: "TestSource",
				URL:  "http://example.invalid/feed.xml",
				Site: "http://example.invalid",
			}},
		}},
		Refresh: RefreshConfig{IntervalMinutes: 15, MaxIntervalMinutes: 60},
	})
	resetFeedCache(t)

	// Empty TokenWeights guarantees GetTopRatedItems short-circuits, so the
	// dashboard test does not need the ML store.
	TokenWeightMu.Lock()
	oldWeights := TokenWeights
	TokenWeights = map[string]float64{}
	TokenWeightMu.Unlock()
	t.Cleanup(func() {
		TokenWeightMu.Lock()
		TokenWeights = oldWeights
		TokenWeightMu.Unlock()
	})

	FeedCacheMu.Lock()
	FeedCache[feedCacheKey("tech", "TestSource")] = &FeedCacheEntry{
		Items: []*FeedItem{{
			Title:       "Hello world",
			Link:        "http://example.invalid/items/1",
			PublishedAt: time.Now().Add(-time.Hour),
		}},
	}
	FeedCacheMu.Unlock()
}

func TestHandleDashboard(t *testing.T) {
	seedDashboardConfig(t)

	rec := httptest.NewRecorder()
	HandleDashboard(rec, httptest.NewRequest(http.MethodGet, "/api/dashboard", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-cache")
	}

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}

	feeds, ok := payload["feeds"].([]any)
	if !ok || len(feeds) != 1 {
		t.Fatalf("feeds = %v, want exactly one group", payload["feeds"])
	}
	group, ok := feeds[0].(map[string]any)
	if !ok {
		t.Fatalf("feeds[0] is not an object: %v", feeds[0])
	}
	items, ok := group["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("group items = %v, want exactly one item", group["items"])
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("items[0] is not an object: %v", items[0])
	}

	// Regression lock: dashboard item payload is slimmed to
	// title/link/publishedAt only.
	wantKeys := map[string]bool{"title": true, "link": true, "publishedAt": true}
	for k := range item {
		if !wantKeys[k] {
			t.Errorf("unexpected item key %q in dashboard payload (keys: %v)", k, keysOf(item))
		}
	}
	for k := range wantKeys {
		if _, ok := item[k]; !ok {
			t.Errorf("missing expected item key %q", k)
		}
	}

	if _, ok := payload["topRated"]; !ok {
		t.Error("topRated key missing from response")
	}
}

func TestHandleDashboardRejectsNonGet(t *testing.T) {
	seedDashboardConfig(t)
	rec := httptest.NewRecorder()
	HandleDashboard(rec, httptest.NewRequest(http.MethodPost, "/api/dashboard", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
	if got := rec.Body.String(); got != "Method not allowed\n" {
		t.Errorf("body = %q, want %q", got, "Method not allowed\n")
	}
}

func TestHandleFrontendUnknownPath(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleFrontend(rec, httptest.NewRequest(http.MethodGet, "/no-such-asset.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestHandleFrontendServesShell(t *testing.T) {
	// frontendDir is "./frontend", relative to the process working
	// directory; tests run from backend/, so move to the repo root.
	t.Chdir("..")
	cases := []struct {
		path        string
		contentType string
	}{
		{"/index.html", "text/html"},
		{"/styles.css", "text/css"},
		{"/scripts.js", "application/javascript"},
		{"/auth.js", "application/javascript"},
		{"/admin.js", "application/javascript"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		HandleFrontend(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.contentType) {
			t.Errorf("%s: Content-Type = %q, want prefix %q", tc.path, got, tc.contentType)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s: empty body", tc.path)
		}
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestHandleClickFeedbackPersistFailure verifies the failure contract: when
// the event cannot be persisted the endpoint reports 500 instead of claiming
// the click was recorded (the frontend fires feedback fetches without awaiting,
// so a wrong 200 would silently lose the signal).
func TestHandleClickFeedbackPersistFailure(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{ClickWeight: 1.0}})

	// Closing the store makes SaveClickEvent fail on its first query.
	CloseStore()

	rec := postClickFeedback(t, `{"itemTitle":"Kubernetes release news","itemLink":"http://example.invalid/a","source":"S","category":"C"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500 on persist failure", rec.Code)
	}
}
