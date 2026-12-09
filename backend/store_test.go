package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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
