package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"
)

// ===== HandleAdminStatus =====

// B18 regression lock: HandleAdminStatus must reject non-GET methods with
// 405 instead of serving the snapshot.
func TestHandleAdminStatusRejectsNonGet(t *testing.T) {
	setCfg(t, Config{})
	rec := httptest.NewRecorder()
	HandleAdminStatus(rec, httptest.NewRequest(http.MethodPost, "/api/admin/status", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}
}

// B18 regression lock: the admin status snapshot must echo server identity,
// per-feed cache state, ML configuration, token weights, and click-event
// counts from live globals — not from a stale or empty view.
func TestHandleAdminStatusSnapshot(t *testing.T) {
	setCfg(t, Config{
		Server: ServerConfig{Port: 9090},
		Feeds: []FeedCategory{{
			Category: "tech",
			Color:    "#4ba6cd",
			Sources: []FeedSource{
				{Name: "HN", URL: "http://127.0.0.1:1/hn.rss", Site: "https://news.ycombinator.com"},
				{Name: "Override", URL: "http://127.0.0.1:1/o.rss", IntervalMinutes: 30, Disabled: true},
			},
		}},
		ML: MLConfig{MaxItemAgeHours: 48, ClickWeight: 0.5, TokenDecayPerDay: 0.9, RetentionDays: 30, DBPath: "data/ml.db"},
	})
	resetFeedCache(t)
	openTempStore(t)
	initTempAuth(t)

	oldVersion := AppVersion
	AppVersion = "test-v9.9"
	t.Cleanup(func() { AppVersion = oldVersion })

	// Seed the HN cache entry with every field the snapshot exposes.
	lastFetch := time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)
	FeedCacheMu.Lock()
	FeedCache["tech:HN"] = &FeedCacheEntry{
		Items:             []*FeedItem{{Title: "a"}, {Title: "b"}},
		ETag:              `W/"abc"`,
		LastFetch:         lastFetch,
		NextRefresh:       lastFetch.Add(15 * time.Minute),
		Interval:          15 * time.Minute,
		LastError:         "dial boom",
		ConsecutiveErrors: 3,
	}
	FeedCacheMu.Unlock()

	setTokenWeights(t, map[string]float64{"golang": 2, "rust": 1, "news": 0.5})

	for _, ev := range []ClickFeedback{
		{ItemKey: "k1", ItemTitle: "golang release", ItemLink: "http://e/1", Source: "HN", Category: "tech", Timestamp: time.Now()},
		{ItemKey: "k2", ItemTitle: "rust news", ItemLink: "http://e/2", Source: "BBC", Category: "news", Timestamp: time.Now()},
	} {
		if err := SaveClickEvent(ev); err != nil {
			t.Fatalf("SaveClickEvent: %v", err)
		}
	}

	rec := httptest.NewRecorder()
	HandleAdminStatus(rec, httptest.NewRequest(http.MethodGet, "/api/admin/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}

	var resp AdminStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body is not JSON (%q): %v", rec.Body.String(), err)
	}

	// Server block.
	if resp.Server.Version != "test-v9.9" {
		t.Errorf("server.version = %q, want test-v9.9", resp.Server.Version)
	}
	if resp.Server.Port != 9090 {
		t.Errorf("server.port = %d, want 9090", resp.Server.Port)
	}
	if _, err := time.Parse(time.RFC3339, resp.Server.StartTime); err != nil {
		t.Errorf("server.startTime %q is not RFC3339: %v", resp.Server.StartTime, err)
	}
	if resp.Server.UptimeSeconds < 0 {
		t.Errorf("server.uptimeSeconds = %d, want >= 0", resp.Server.UptimeSeconds)
	}
	if resp.Server.AuthConfigured {
		t.Error("server.authConfigured = true, want false (no passkeys enrolled)")
	}

	// Feeds block: HN carries the seeded cache state; Override has no cache
	// entry and must report zero values plus its config flags.
	if len(resp.Feeds) != 2 {
		t.Fatalf("feeds = %d entries, want 2: %+v", len(resp.Feeds), resp.Feeds)
	}
	bySource := map[string]AdminFeedInfo{}
	for _, f := range resp.Feeds {
		bySource[f.Source] = f
	}
	hn, ok := bySource["HN"]
	if !ok {
		t.Fatalf("feeds missing HN: %+v", resp.Feeds)
	}
	if hn.Category != "tech" || hn.Color != "#4ba6cd" || hn.URL != "http://127.0.0.1:1/hn.rss" || hn.SiteURL != "https://news.ycombinator.com" {
		t.Errorf("HN identity fields = %+v", hn)
	}
	if hn.ItemCount != 2 {
		t.Errorf("HN itemCount = %d, want 2", hn.ItemCount)
	}
	if hn.LastFetch != "2026-05-06T12:00:00Z" {
		t.Errorf("HN lastFetch = %q, want 2026-05-06T12:00:00Z", hn.LastFetch)
	}
	if hn.NextRefresh != "2026-05-06T12:15:00Z" {
		t.Errorf("HN nextRefresh = %q, want 2026-05-06T12:15:00Z", hn.NextRefresh)
	}
	if hn.IntervalMinutes != 15 {
		t.Errorf("HN intervalMinutes = %d, want 15", hn.IntervalMinutes)
	}
	if !hn.HasETag {
		t.Error("HN hasETag = false, want true")
	}
	if hn.LastError != "dial boom" || hn.ConsecutiveErrors != 3 {
		t.Errorf("HN error state = %q/%d, want %q/3", hn.LastError, hn.ConsecutiveErrors, "dial boom")
	}
	if hn.Disabled || hn.IntervalOverride != 0 {
		t.Errorf("HN disabled/override = %v/%d, want false/0", hn.Disabled, hn.IntervalOverride)
	}
	ov, ok := bySource["Override"]
	if !ok {
		t.Fatalf("feeds missing Override: %+v", resp.Feeds)
	}
	if !ov.Disabled || ov.IntervalOverride != 30 {
		t.Errorf("Override disabled/override = %v/%d, want true/30", ov.Disabled, ov.IntervalOverride)
	}
	if ov.ItemCount != 0 || ov.LastFetch != "" || ov.NextRefresh != "" || ov.HasETag || ov.LastError != "" || ov.ConsecutiveErrors != 0 {
		t.Errorf("uncached Override reports non-zero cache state: %+v", ov)
	}

	// ML block. The two click events also added their tokens ("release", and
	// bumps to rust/news) to the weights: 4 tokens total, still descending.
	if resp.ML.TokenCount != 4 {
		t.Errorf("ml.tokenCount = %d, want 4", resp.ML.TokenCount)
	}
	if len(resp.ML.TopTokens) != 4 {
		t.Fatalf("ml.topTokens = %d entries, want 4", len(resp.ML.TopTokens))
	}
	if resp.ML.TopTokens[0].Token != "golang" || resp.ML.TopTokens[1].Token != "rust" ||
		resp.ML.TopTokens[2].Token != "news" || resp.ML.TopTokens[3].Token != "release" {
		t.Errorf("ml.topTokens order = %+v, want golang, rust, news, release", resp.ML.TopTokens)
	}
	if resp.ML.MaxItemAgeHours != 48 || resp.ML.ClickWeight != 0.5 ||
		resp.ML.TokenDecayPerDay != 0.9 || resp.ML.RetentionDays != 30 || resp.ML.DBPath != "data/ml.db" {
		t.Errorf("ml config echo = %+v", resp.ML)
	}

	// DB block.
	if resp.DB.ClickEventCount != 2 {
		t.Errorf("db.clickEventCount = %d, want 2", resp.DB.ClickEventCount)
	}
	if len(resp.DB.RecentClicks) != 2 {
		t.Fatalf("db.recentClicks = %d entries, want 2", len(resp.DB.RecentClicks))
	}
	for _, c := range resp.DB.RecentClicks {
		if _, err := time.Parse(time.RFC3339, c.ClickedAt); err != nil {
			t.Errorf("db.recentClicks clickedAt %q is not RFC3339: %v", c.ClickedAt, err)
		}
	}

	// Runtime block.
	if resp.Runtime.GoVersion != runtime.Version() {
		t.Errorf("runtime.goVersion = %q, want %q", resp.Runtime.GoVersion, runtime.Version())
	}
	if resp.Runtime.NumCPU != runtime.NumCPU() {
		t.Errorf("runtime.numCPU = %d, want %d", resp.Runtime.NumCPU, runtime.NumCPU())
	}
	if resp.Runtime.NumGoroutine <= 0 {
		t.Errorf("runtime.numGoroutine = %d, want > 0", resp.Runtime.NumGoroutine)
	}
}

// ===== HandleAdminRefresh =====

// B18 regression lock: HandleAdminRefresh must reject non-POST methods and
// malformed JSON bodies with 400.
func TestHandleAdminRefreshValidation(t *testing.T) {
	setCfg(t, Config{})

	rec := httptest.NewRecorder()
	HandleAdminRefresh(rec, httptest.NewRequest(http.MethodGet, "/api/admin/refresh", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postFeedJSON(t, HandleAdminRefresh, "{not json")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid body status = %d, want 400", rec.Code)
	}
}

// B18 regression lock: the refresh endpoint must trigger exactly the enabled
// feeds selected by the optional category/source filter, skip paused feeds,
// and 404 when the filter matches nothing — including when the matching
// category is not the first one in the config.
func TestHandleAdminRefreshTriggersSelectedFeeds(t *testing.T) {
	feedURL := startRSSServer(t)
	setCfg(t, Config{Feeds: []FeedCategory{
		{Category: "tech", Sources: []FeedSource{{Name: "HN", URL: feedURL + "/hn"}}},
		{Category: "news", Sources: []FeedSource{
			{Name: "BBC", URL: feedURL + "/bbc"},
			{Name: "Paused", URL: feedURL + "/paused", Disabled: true},
		}},
	}})
	resetFeedCache(t)

	// Empty body refreshes every enabled feed (2; Paused is skipped).
	rec := postFeedJSON(t, HandleAdminRefresh, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["feeds"] != float64(2) {
		t.Errorf("empty body feeds = %v, want 2", body["feeds"])
	}
	waitForAsyncFetch(t, "tech:HN")
	waitForAsyncFetch(t, "news:BBC")

	// Source filter refreshes only that source.
	rec = postFeedJSON(t, HandleAdminRefresh, `{"source":"BBC"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("source filter status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["feeds"] != float64(1) {
		t.Errorf("source filter feeds = %v, want 1", body["feeds"])
	}
	waitForAsyncFetch(t, "news:BBC")

	// Category filter on the SECOND category must still refresh its feed.
	rec = postFeedJSON(t, HandleAdminRefresh, `{"category":"news"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("category filter status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["feeds"] != float64(1) {
		t.Errorf("category filter feeds = %v, want 1", body["feeds"])
	}
	waitForAsyncFetch(t, "news:BBC")

	// Filters that match nothing are 404, not a silent zero refresh.
	rec = postFeedJSON(t, HandleAdminRefresh, `{"source":"Ghost"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown source status = %d, want 404", rec.Code)
	}
	rec = postFeedJSON(t, HandleAdminRefresh, `{"category":"ghost"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown category status = %d, want 404", rec.Code)
	}
	// A filter matching only a paused feed also matches nothing refreshable.
	rec = postFeedJSON(t, HandleAdminRefresh, `{"source":"Paused"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("paused-only source status = %d, want 404", rec.Code)
	}
}

// ===== getAdminFeedInfos / getAdminMLInfo / getAdminDBInfo =====

// B18 regression lock: a configured source without a cache entry must appear
// in the feed infos with zero-valued cache fields, not be dropped or panic.
func TestGetAdminFeedInfosUncachedFeedHasZeroValues(t *testing.T) {
	setCfg(t, initialFeedsCfg())
	resetFeedCache(t)

	infos := getAdminFeedInfos()
	if len(infos) != 1 {
		t.Fatalf("infos = %d entries, want 1: %+v", len(infos), infos)
	}
	info := infos[0]
	if info.Category != "tech" || info.Source != "HN" || info.URL != "http://127.0.0.1:1/hn.rss" {
		t.Errorf("identity fields = %+v", info)
	}
	if info.ItemCount != 0 || info.LastFetch != "" || info.NextRefresh != "" ||
		info.IntervalMinutes != 0 || info.HasETag || info.LastError != "" || info.ConsecutiveErrors != 0 {
		t.Errorf("uncached feed reports non-zero cache state: %+v", info)
	}
}

// B18 regression lock: with no learned weights and no click events, the ML
// and DB info blocks must report empty (non-nil) collections and echo config.
func TestGetAdminMLInfoAndDBInfoEmpty(t *testing.T) {
	setCfg(t, Config{ML: MLConfig{MaxItemAgeHours: 24, ClickWeight: 1, TokenDecayPerDay: 0.95, RetentionDays: 14, DBPath: "x.db"}})
	openTempStore(t) // TokenWeights = {} and a fresh empty click_events table

	ml := getAdminMLInfo()
	if ml.TokenCount != 0 {
		t.Errorf("tokenCount = %d, want 0", ml.TokenCount)
	}
	if ml.TopTokens == nil || len(ml.TopTokens) != 0 {
		t.Errorf("topTokens = %v, want empty non-nil", ml.TopTokens)
	}
	if ml.MaxItemAgeHours != 24 || ml.ClickWeight != 1 || ml.TokenDecayPerDay != 0.95 ||
		ml.RetentionDays != 14 || ml.DBPath != "x.db" {
		t.Errorf("ml config echo = %+v", ml)
	}

	dbInfo := getAdminDBInfo()
	if dbInfo.ClickEventCount != 0 {
		t.Errorf("clickEventCount = %d, want 0", dbInfo.ClickEventCount)
	}
	if dbInfo.RecentClicks == nil || len(dbInfo.RecentClicks) != 0 {
		t.Errorf("recentClicks = %v, want empty non-nil", dbInfo.RecentClicks)
	}
}
