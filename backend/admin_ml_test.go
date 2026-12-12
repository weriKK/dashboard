package backend

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func postAdminJSON(t *testing.T, handler func(http.ResponseWriter, *http.Request), body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/admin/ml", strings.NewReader(body)))
	return rec
}

func TestHandleAdminMLReset(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{ClickWeight: 1.0}})

	if err := SaveClickEvent(ClickFeedback{
		ItemKey: "k1", ItemTitle: "golang release", ItemLink: "http://example.invalid/1",
		Source: "HN", Category: "tech", Timestamp: time.Now(),
	}); err != nil {
		t.Fatalf("SaveClickEvent: %v", err)
	}
	TokenWeightMu.RLock()
	seeded := len(TokenWeights)
	TokenWeightMu.RUnlock()
	if seeded == 0 {
		t.Fatal("seed click did not produce token weights")
	}

	rec := httptest.NewRecorder()
	HandleAdminMLReset(rec, httptest.NewRequest(http.MethodGet, "/admin/ml", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postAdminJSON(t, HandleAdminMLReset, "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "token weights reset" {
		t.Errorf("status = %v, want token weights reset", body["status"])
	}

	TokenWeightMu.RLock()
	remaining := len(TokenWeights)
	TokenWeightMu.RUnlock()
	if remaining != 0 {
		t.Errorf("TokenWeights has %d entries after reset, want 0", remaining)
	}
	count, err := CountClickEvents()
	if err != nil {
		t.Fatalf("CountClickEvents: %v", err)
	}
	if count != 1 {
		t.Errorf("click_events count = %d after reset, want 1 (reset only clears weights)", count)
	}
	var weightRows int
	if err := db.QueryRow("SELECT COUNT(*) FROM token_weights").Scan(&weightRows); err != nil {
		t.Fatalf("count token_weights: %v", err)
	}
	if weightRows != 0 {
		t.Errorf("token_weights rows = %d after reset, want 0", weightRows)
	}
}

func TestHandleAdminMLPrune(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{RetentionDays: 30}})

	old := time.Now().AddDate(0, 0, -60)
	recent := time.Now()
	for _, ts := range []time.Time{old, old, recent} {
		if _, err := db.Exec(
			`INSERT INTO click_events (item_key, title, link, source, category, clicked_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			"k", "t", "l", "s", "c", ts,
		); err != nil {
			t.Fatalf("insert click event: %v", err)
		}
	}

	rec := httptest.NewRecorder()
	HandleAdminMLPrune(rec, httptest.NewRequest(http.MethodGet, "/admin/ml", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postAdminJSON(t, HandleAdminMLPrune, "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "pruned" {
		t.Errorf("status = %v, want pruned", body["status"])
	}

	count, err := CountClickEvents()
	if err != nil {
		t.Fatalf("CountClickEvents: %v", err)
	}
	if count != 1 {
		t.Errorf("click_events count = %d after prune, want 1 (only the recent event)", count)
	}
}

func TestHandleAdminMLDecay(t *testing.T) {
	openTempStore(t)
	setCfg(t, Config{ML: MLConfig{TokenDecayPerDay: 0.5}})

	// A weight last updated 2 days ago must decay by 0.5^2 = 0.25.
	stale := time.Now().Add(-48 * time.Hour)
	if _, err := db.Exec(
		`INSERT INTO token_weights (token, weight, updated_at) VALUES (?, ?, ?)`,
		"golang", 2.0, stale,
	); err != nil {
		t.Fatalf("insert token weight: %v", err)
	}
	TokenWeightMu.Lock()
	TokenWeights["golang"] = 2.0
	TokenWeightMu.Unlock()

	rec := httptest.NewRecorder()
	HandleAdminMLDecay(rec, httptest.NewRequest(http.MethodGet, "/admin/ml", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}

	rec = postAdminJSON(t, HandleAdminMLDecay, "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if body := decodeAdminBody(t, rec); body["status"] != "decay applied" {
		t.Errorf("status = %v, want decay applied", body["status"])
	}

	TokenWeightMu.RLock()
	got := TokenWeights["golang"]
	TokenWeightMu.RUnlock()
	if got >= 2.0 {
		t.Errorf("weight = %v after decay, want < 2.0", got)
	}
	if diff := got - 0.5; diff > 0.01 || diff < -0.01 {
		t.Errorf("weight = %v after 2-day decay at 0.5/day, want ~0.5", got)
	}

	// Decay factor outside (0, 1) is a no-op but still succeeds.
	setCfg(t, Config{ML: MLConfig{TokenDecayPerDay: 0}})
	rec = postAdminJSON(t, HandleAdminMLDecay, "{}")
	if rec.Code != http.StatusOK {
		t.Errorf("zero-decay status = %d, want 200", rec.Code)
	}
	TokenWeightMu.RLock()
	unchanged := TokenWeights["golang"]
	TokenWeightMu.RUnlock()
	if unchanged != got {
		t.Errorf("weight changed on no-op decay: %v -> %v", got, unchanged)
	}
}
