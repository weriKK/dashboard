package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// openTempStore points the global ML store at a fresh SQLite file in
// t.TempDir() and restores the previous globals afterwards, so tests never
// touch the real data/ directory.
func openTempStore(t *testing.T) {
	t.Helper()
	oldDB := db
	if err := OpenStore(filepath.Join(t.TempDir(), "ml_test.db")); err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() {
		CloseStore()
		db = oldDB
	})

	oldWeights := TokenWeights
	TokenWeights = map[string]float64{}
	t.Cleanup(func() {
		TokenWeightMu.Lock()
		TokenWeights = oldWeights
		TokenWeightMu.Unlock()
	})
}

func postClickFeedback(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback", strings.NewReader(body))
	HandleClickFeedback(rec, req)
	return rec
}

func TestHandleClickFeedback(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{ClickWeight: 1.0}})

	rec := postClickFeedback(t, `{"itemTitle":"Kubernetes release news","itemLink":"http://example.invalid/a","source":"S","category":"C"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["status"] != "recorded" {
		t.Errorf("body = %v, want status=recorded", body)
	}

	// Event persisted with link as the stable identity key.
	n, err := CountClickEvents()
	if err != nil || n != 1 {
		t.Fatalf("CountClickEvents = %d, %v; want 1", n, err)
	}
	events, err := RecentClickEvents(10)
	if err != nil || len(events) != 1 {
		t.Fatalf("RecentClickEvents = %d, %v; want 1", len(events), err)
	}
	if events[0].Title != "Kubernetes release news" {
		t.Errorf("event title = %q", events[0].Title)
	}

	TokenWeightMu.RLock()
	weightsAfterFirst := len(TokenWeights)
	totalAfterFirst := 0.0
	for _, w := range TokenWeights {
		totalAfterFirst += w
	}
	TokenWeightMu.RUnlock()
	if weightsAfterFirst != 3 {
		t.Errorf("TokenWeights size = %d, want 3 (kubernetes, release, news)", weightsAfterFirst)
	}
	if totalAfterFirst <= 0 {
		t.Errorf("total weight = %v, want > 0", totalAfterFirst)
	}

	// Second click on the same item within the dedup window records the
	// event but must not change weights.
	postClickFeedback(t, `{"itemTitle":"Kubernetes release news","itemLink":"http://example.invalid/a","source":"S","category":"C"}`)
	n, _ = CountClickEvents()
	if n != 2 {
		t.Errorf("CountClickEvents = %d, want 2 after duplicate click", n)
	}
	TokenWeightMu.RLock()
	totalAfterSecond := 0.0
	for _, w := range TokenWeights {
		totalAfterSecond += w
	}
	TokenWeightMu.RUnlock()
	if totalAfterSecond != totalAfterFirst {
		t.Errorf("weights changed on duplicate click: %v -> %v", totalAfterFirst, totalAfterSecond)
	}

	// Item without a link falls back to title as the identity key.
	postClickFeedback(t, `{"itemTitle":"Unique untitled story","itemLink":"","source":"S","category":"C"}`)
	n, _ = CountClickEvents()
	if n != 3 {
		t.Errorf("CountClickEvents = %d, want 3", n)
	}
}

func TestHandleClickFeedbackBadRequests(t *testing.T) {
	openTempStore(t)

	rec := postClickFeedback(t, `{not json`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
	if got := rec.Body.String(); got != "Invalid request body\n" {
		t.Errorf("body = %q, want %q", got, "Invalid request body\n")
	}

	rec = httptest.NewRecorder()
	HandleClickFeedback(rec, httptest.NewRequest(http.MethodGet, "/api/feedback", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}
}

// B18 regression lock: RecentClickEvents must order by clicked_at descending
// with id descending as the tie-breaker, honor the limit, format clickedAt
// as UTC RFC3339, and return an empty non-nil slice on an empty table.
func TestRecentClickEventsOrderingAndLimit(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{ClickWeight: 1.0}})

	base := time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)
	events := []ClickFeedback{
		{ItemKey: "k1", ItemTitle: "oldest", ItemLink: "http://e/1", Source: "HN", Category: "tech", Timestamp: base},
		{ItemKey: "k2", ItemTitle: "middle", ItemLink: "http://e/2", Source: "HN", Category: "tech", Timestamp: base.Add(time.Hour)},
		{ItemKey: "k3", ItemTitle: "newest-a", ItemLink: "http://e/3", Source: "BBC", Category: "news", Timestamp: base.Add(2 * time.Hour)},
		{ItemKey: "k4", ItemTitle: "newest-b", ItemLink: "http://e/4", Source: "BBC", Category: "news", Timestamp: base.Add(2 * time.Hour)},
	}
	for _, ev := range events {
		if err := SaveClickEvent(ev); err != nil {
			t.Fatalf("SaveClickEvent(%s): %v", ev.ItemKey, err)
		}
	}

	got, err := RecentClickEvents(10)
	if err != nil {
		t.Fatalf("RecentClickEvents: %v", err)
	}
	// k3 and k4 share clicked_at; the higher id (k4) must come first.
	if len(got) != 4 {
		t.Fatalf("events = %d, want 4: %+v", len(got), got)
	}
	wantOrder := []string{"newest-b", "newest-a", "middle", "oldest"}
	for i, wantTitle := range wantOrder {
		if got[i].Title != wantTitle {
			t.Errorf("event %d title = %q, want %q", i, got[i].Title, wantTitle)
		}
	}
	if got[0].ClickedAt != "2026-05-06T14:00:00Z" {
		t.Errorf("clickedAt = %q, want 2026-05-06T14:00:00Z", got[0].ClickedAt)
	}

	got, err = RecentClickEvents(2)
	if err != nil {
		t.Fatalf("RecentClickEvents(2): %v", err)
	}
	if len(got) != 2 || got[0].Title != "newest-b" || got[1].Title != "newest-a" {
		t.Errorf("RecentClickEvents(2) = %+v, want newest-b then newest-a", got)
	}
}

// B18 regression lock: an empty click_events table yields an empty non-nil
// slice rather than nil or an error.
func TestRecentClickEventsEmpty(t *testing.T) {
	openTempStore(t)
	got, err := RecentClickEvents(5)
	if err != nil {
		t.Fatalf("RecentClickEvents: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("RecentClickEvents on empty table = %v, want empty non-nil", got)
	}
}

// B18 regression lock: TopTokens must return tokens sorted by weight
// descending, truncate to n, and return empty non-nil slices for n <= 0 or
// empty weights.
func TestTopTokens(t *testing.T) {
	setTokenWeights(t, map[string]float64{"a": 5, "b": 4, "c": 3, "d": 2, "e": 1})

	TokenWeightMu.RLock()
	got := TopTokens(3)
	TokenWeightMu.RUnlock()
	if len(got) != 3 || got[0].Token != "a" || got[1].Token != "b" || got[2].Token != "c" {
		t.Errorf("TopTokens(3) = %+v, want a, b, c", got)
	}

	TokenWeightMu.RLock()
	got = TopTokens(10)
	TokenWeightMu.RUnlock()
	if len(got) != 5 {
		t.Errorf("TopTokens(10) = %d entries, want all 5", len(got))
	}

	TokenWeightMu.RLock()
	got = TopTokens(0)
	TokenWeightMu.RUnlock()
	if got == nil || len(got) != 0 {
		t.Errorf("TopTokens(0) = %v, want empty non-nil", got)
	}

	setTokenWeights(t, map[string]float64{})
	TokenWeightMu.RLock()
	got = TopTokens(5)
	TokenWeightMu.RUnlock()
	if got == nil || len(got) != 0 {
		t.Errorf("TopTokens on empty weights = %v, want empty non-nil", got)
	}
}

// B18 regression lock: LoadTokenWeights must replace the in-memory map with
// the database rows (dropping stale entries) and yield an empty non-nil map
// for an empty table.
func TestLoadTokenWeights(t *testing.T) {
	openTempStore(t)

	now := time.Now()
	if _, err := db.Exec(
		`INSERT INTO token_weights (token, weight, updated_at) VALUES (?, ?, ?), (?, ?, ?), (?, ?, ?)`,
		"golang", 2.5, now, "rust", 1.0, now, "news", 0.5, now); err != nil {
		t.Fatalf("seed token_weights: %v", err)
	}

	// A stale in-memory entry must be replaced, not merged.
	setTokenWeights(t, map[string]float64{"stale": 9.0})
	if err := LoadTokenWeights(); err != nil {
		t.Fatalf("LoadTokenWeights: %v", err)
	}
	TokenWeightMu.RLock()
	got := map[string]float64{}
	for k, v := range TokenWeights {
		got[k] = v
	}
	TokenWeightMu.RUnlock()
	want := map[string]float64{"golang": 2.5, "rust": 1.0, "news": 0.5}
	if len(got) != len(want) {
		t.Fatalf("TokenWeights = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("TokenWeights[%q] = %v, want %v", k, got[k], v)
		}
	}

	// An emptied table yields an empty non-nil map.
	if _, err := db.Exec(`DELETE FROM token_weights`); err != nil {
		t.Fatalf("clear token_weights: %v", err)
	}
	if err := LoadTokenWeights(); err != nil {
		t.Fatalf("LoadTokenWeights on empty table: %v", err)
	}
	TokenWeightMu.RLock()
	empty := TokenWeights
	TokenWeightMu.RUnlock()
	if empty == nil || len(empty) != 0 {
		t.Errorf("TokenWeights after empty load = %v, want empty non-nil map", empty)
	}
}
