package backend

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// writeTempConfig chdirs the test into a fresh temp dir containing an
// initial config.yaml, so SaveConfigFile's relative "config.yaml" path
// lands in the temp dir instead of the repo's real config file.
func writeTempConfig(t *testing.T, contents string) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.yaml", []byte(contents), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
}

// initialFeedsYAML is the on-disk config used by feed admin tests: one
// category with one source.
const initialFeedsYAML = `feeds:
  - category: tech
    color: "#4ba6cd"
    sources:
      - name: HN
        url: http://127.0.0.1:1/hn.rss
`

// initialFeedsCfg mirrors initialFeedsYAML in memory.
func initialFeedsCfg() Config {
	return Config{Feeds: []FeedCategory{{
		Category: "tech",
		Color:    "#4ba6cd",
		Sources:  []FeedSource{{Name: "HN", URL: "http://127.0.0.1:1/hn.rss"}},
	}}}
}

func postFeedJSON(t *testing.T, handler func(http.ResponseWriter, *http.Request), body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/admin/feeds", strings.NewReader(body)))
	return rec
}

func decodeAdminBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON (%q): %v", rec.Body.String(), err)
	}
	return body
}

// startRSSServer serves a minimal valid RSS feed until the test ends, so
// admin-triggered async fetches succeed on the first attempt instead of
// burning the 1s/3s/9s retry backoffs.
func startRSSServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`+
			`<rss version="2.0"><channel><title>Test</title>`+
			`<item><title>Item</title><link>http://example.invalid/item</link><guid>g1</guid></item>`+
			`</channel></rss>`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// waitForAsyncFetch blocks until the background fetch goroutine spawned by
// FetchFeedAsync for cacheKey has finished (its fetch mutex is free again),
// so the test's cache/config cleanup cannot race with the goroutine's cache
// write. FetchFeed publishes under the same mutex, so once it is free the
// cache write has landed.
func waitForAsyncFetch(t *testing.T, cacheKey string) {
	t.Helper()
	// Give the spawned goroutine time to acquire the fetch mutex before
	// polling for its release; otherwise a TryLock success could be observed
	// before the goroutine ever locked, and its cache write could still land
	// after this test's cleanup restores the maps.
	time.Sleep(100 * time.Millisecond)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu := getFeedFetchMu(cacheKey)
		if mu.TryLock() {
			mu.Unlock()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("async fetch for %s did not finish within 10s", cacheKey)
}

func TestHandleAdminFeedSaveValidation(t *testing.T) {
	setCfg(t, Config{})

	rec := httptest.NewRecorder()
	HandleAdminFeedSave(rec, httptest.NewRequest(http.MethodGet, "/admin/feeds", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedSave, "{not json")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid body status = %d, want 400", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedSave, `{"category":"tech","name":"HN"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing url status = %d, want 400", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"tech","name":"HN","url":"ftp://example.invalid/f"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("non-http url status = %d, want 400", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"tech","name":"HN","url":"http://example.invalid/f","intervalMinutes":1441}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("interval out of range status = %d, want 400", rec.Code)
	}
}

func TestHandleAdminFeedSaveAddsAndPersists(t *testing.T) {
	writeTempConfig(t, initialFeedsYAML)
	setCfg(t, initialFeedsCfg())
	resetFeedCache(t)
	feedURL := startRSSServer(t) + "/feed"

	rec := postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"news","name":"BBC","url":"`+feedURL+`","color":"#ff0000"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	body := decodeAdminBody(t, rec)
	if body["status"] != "added" {
		t.Errorf("status = %v, want added", body["status"])
	}

	// The new category and source must be persisted to config.yaml.
	data, err := os.ReadFile("config.yaml")
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(data), "news") || !strings.Contains(string(data), "BBC") {
		t.Errorf("config.yaml missing new category/source:\n%s", data)
	}

	// The live cache must have an entry for the new feed.
	FeedCacheMu.RLock()
	_, cached := FeedCache["news:BBC"]
	FeedCacheMu.RUnlock()
	if !cached {
		t.Error("FeedCache missing entry news:BBC after save")
	}
	waitForAsyncFetch(t, "news:BBC")

	// A duplicate name in the same category is rejected.
	rec = postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"news","name":"BBC","url":"`+feedURL+`2"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("duplicate status = %d, want 409", rec.Code)
	}
}

func TestHandleAdminFeedSaveEditsAndPersists(t *testing.T) {
	writeTempConfig(t, initialFeedsYAML)
	cfg := initialFeedsCfg()
	cfg.Feeds[0].Sources[0].Disabled = true // paused state must survive edits
	setCfg(t, cfg)
	resetFeedCache(t)
	feedURL := startRSSServer(t) + "/feed"
	FeedCacheMu.Lock()
	FeedCache["tech:HN"] = newCacheEntry(FeedSource{Name: "HN", URL: "http://127.0.0.1:1/hn.rss"})
	FeedCacheMu.Unlock()

	// Rename HN -> HackerNews in place.
	rec := postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"tech","name":"HackerNews","url":"`+feedURL+`","oldName":"HN"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "updated" {
		t.Errorf("status = %v, want updated", body["status"])
	}

	data, err := os.ReadFile("config.yaml")
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(data), "HackerNews") || strings.Contains(string(data), "name: HN\n") {
		t.Errorf("config.yaml not updated for rename:\n%s", data)
	}

	// Cache: old key removed, new key present.
	FeedCacheMu.RLock()
	_, oldCached := FeedCache["tech:HN"]
	_, newCached := FeedCache["tech:HackerNews"]
	FeedCacheMu.RUnlock()
	if oldCached {
		t.Error("FeedCache still has old key tech:HN after rename")
	}
	if !newCached {
		t.Fatal("FeedCache missing new key tech:HackerNews after rename")
	}
	waitForAsyncFetch(t, "tech:HackerNews")

	// The paused state must survive the edit.
	CfgMu.RLock()
	disabled := Cfg.Feeds[0].Sources[0].Disabled
	CfgMu.RUnlock()
	if !disabled {
		t.Error("renamed feed lost its paused state")
	}

	// Editing a source that does not exist is 404.
	rec = postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"tech","name":"X","url":"http://127.0.0.1:1/x.rss","oldName":"Ghost"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing oldName status = %d, want 404", rec.Code)
	}

	// Editing in a category that does not exist is 404.
	rec = postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"ghost","name":"X","url":"http://127.0.0.1:1/x.rss","oldName":"HN"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing category status = %d, want 404", rec.Code)
	}
}

func TestHandleAdminFeedSavePersistFailure(t *testing.T) {
	// config.yaml exists but is a directory: patching fails and the atomic
	// rename-over-directory also fails, so the handler must return 500.
	t.Chdir(t.TempDir())
	if err := os.Mkdir("config.yaml", 0o755); err != nil {
		t.Fatalf("mkdir config.yaml: %v", err)
	}
	setCfg(t, initialFeedsCfg())
	resetFeedCache(t)

	rec := postFeedJSON(t, HandleAdminFeedSave,
		`{"category":"tech","name":"HN2","url":"http://127.0.0.1:1/hn2.rss"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("persist failure status = %d, want 500 (body %q)", rec.Code, rec.Body.String())
	}
}

func TestHandleAdminFeedDelete(t *testing.T) {
	setCfg(t, Config{})

	rec := httptest.NewRecorder()
	HandleAdminFeedDelete(rec, httptest.NewRequest(http.MethodGet, "/admin/feeds", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedDelete, `{"category":"tech"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing name status = %d, want 400", rec.Code)
	}

	writeTempConfig(t, initialFeedsYAML)
	setCfg(t, initialFeedsCfg())
	resetFeedCache(t)
	FeedCacheMu.Lock()
	FeedCache["tech:HN"] = newCacheEntry(FeedSource{Name: "HN", URL: "http://127.0.0.1:1/hn.rss"})
	FeedCacheMu.Unlock()

	rec = postFeedJSON(t, HandleAdminFeedDelete, `{"category":"ghost","name":"HN"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing category status = %d, want 404", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedDelete, `{"category":"tech","name":"Ghost"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing feed status = %d, want 404", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedDelete, `{"category":"tech","name":"HN"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "removed" {
		t.Errorf("status = %v, want removed", body["status"])
	}

	data, err := os.ReadFile("config.yaml")
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if strings.Contains(string(data), "HN") {
		t.Errorf("config.yaml still contains deleted feed:\n%s", data)
	}

	FeedCacheMu.RLock()
	_, cached := FeedCache["tech:HN"]
	FeedCacheMu.RUnlock()
	if cached {
		t.Error("FeedCache still has tech:HN after delete")
	}
}

func TestHandleAdminFeedToggle(t *testing.T) {
	setCfg(t, Config{})

	rec := httptest.NewRecorder()
	HandleAdminFeedToggle(rec, httptest.NewRequest(http.MethodGet, "/admin/feeds", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedToggle, `{"category":"tech"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing name status = %d, want 400", rec.Code)
	}

	writeTempConfig(t, initialFeedsYAML)
	cfg := initialFeedsCfg()
	cfg.Feeds[0].Sources[0].URL = startRSSServer(t) + "/feed"
	setCfg(t, cfg)
	resetFeedCache(t)
	FeedCacheMu.Lock()
	FeedCache["tech:HN"] = newCacheEntry(FeedSource{Name: "HN", URL: cfg.Feeds[0].Sources[0].URL})
	FeedCacheMu.Unlock()

	rec = postFeedJSON(t, HandleAdminFeedToggle, `{"category":"ghost","name":"HN","disabled":true}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing category status = %d, want 404", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminFeedToggle, `{"category":"tech","name":"Ghost","disabled":true}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing feed status = %d, want 404", rec.Code)
	}

	// Pause: persisted as disabled and cache entry dropped.
	rec = postFeedJSON(t, HandleAdminFeedToggle, `{"category":"tech","name":"HN","disabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "paused" {
		t.Errorf("status = %v, want paused", body["status"])
	}

	data, err := os.ReadFile("config.yaml")
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(data), "disabled: true") {
		t.Errorf("config.yaml missing disabled flag after pause:\n%s", data)
	}

	FeedCacheMu.RLock()
	_, cached := FeedCache["tech:HN"]
	FeedCacheMu.RUnlock()
	if cached {
		t.Error("FeedCache still has tech:HN after pause")
	}

	// Resume: cache entry recreated and status reported as resumed.
	rec = postFeedJSON(t, HandleAdminFeedToggle, `{"category":"tech","name":"HN","disabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "resumed" {
		t.Errorf("status = %v, want resumed", body["status"])
	}

	FeedCacheMu.RLock()
	_, cached = FeedCache["tech:HN"]
	FeedCacheMu.RUnlock()
	if !cached {
		t.Error("FeedCache missing tech:HN after resume")
	}
	waitForAsyncFetch(t, "tech:HN")
}
