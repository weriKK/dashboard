package backend

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// setTokenWeights installs TokenWeights for the duration of one test.
func setTokenWeights(t *testing.T, weights map[string]float64) {
	t.Helper()
	TokenWeightMu.Lock()
	old := TokenWeights
	TokenWeights = weights
	TokenWeightMu.Unlock()
	t.Cleanup(func() {
		TokenWeightMu.Lock()
		TokenWeights = old
		TokenWeightMu.Unlock()
	})
}

func TestNormalizedAffinityScoreDampsByDocFrequency(t *testing.T) {
	setTokenWeights(t, map[string]float64{
		"golang": 2.0,
		"rust":   1.0,
		"common": 3.0,
	})

	// "common" appears in 3 of 4 titles, so its contribution is divided by
	// 1 + sqrt(3); the others have df == 0 and keep full weight. "unknown"
	// has no learned weight and contributes nothing.
	df := map[string]int{"common": 3}
	got := normalizedAffinityScore([]string{"golang", "rust", "common", "unknown"}, df)
	want := 2.0 + 1.0 + 3.0/(1.0+math.Sqrt(3.0))
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("score = %v, want %v", got, want)
	}

	// No words, no weights, or no docFreq entries all score zero.
	if got := normalizedAffinityScore(nil, df); got != 0 {
		t.Errorf("empty words score = %v, want 0", got)
	}
	setTokenWeights(t, map[string]float64{})
	if got := normalizedAffinityScore([]string{"golang"}, df); got != 0 {
		t.Errorf("empty weights score = %v, want 0", got)
	}
}

func TestBuildDocFrequency(t *testing.T) {
	items := []FeedItem{
		{Title: "Golang release"},
		{Title: "golang golang release"}, // Tokenize dedupes within a title
		{Title: "Rust news"},
	}
	df := buildDocFrequency(items)
	for _, tc := range []struct {
		token string
		want  int
	}{
		{"golang", 2},
		{"release", 2},
		{"rust", 1},
		{"news", 1},
	} {
		if got := df[tc.token]; got != tc.want {
			t.Errorf("df[%q] = %d, want %d", tc.token, got, tc.want)
		}
	}
	if len(df) != 4 {
		t.Errorf("df has %d tokens, want 4: %v", len(df), df)
	}

	// Empty input yields an empty (non-nil) map.
	empty := buildDocFrequency(nil)
	if empty == nil || len(empty) != 0 {
		t.Errorf("buildDocFrequency(nil) = %v, want empty map", empty)
	}
}

// B18 regression lock: Tokenize must lowercase, split on non-letter/digit
// runes, drop ASCII stopwords and words of two runes or fewer, de-duplicate,
// and keep Unicode letters and digits of any script.
func TestTokenize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", []string{}},
		{"The Go Programming Language", []string{"programming", "language"}}, // "the" stopword, "go" too short
		{"golang golang GOLANG", []string{"golang"}},                         // lowercased + deduped
		{"the and of or", []string{}},                                        // all stopwords
		{"a b c ab", []string{}},                                             // all too short
		{"Rust, 1.0 released!", []string{"rust", "released"}},                // punctuation splits; digits too short
		{"go 101", []string{"101"}},                                          // digits kept when long enough
		{"Ünïcödé Tëst", []string{"ünïcödé", "tëst"}},                        // Unicode letters kept, lowercased
		{"日本語", []string{"日本語"}},                                             // CJK run kept as one token
	} {
		got := Tokenize(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Tokenize(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// B18 regression lock: GetTopRatedItems must return an empty slice for a
// non-positive limit or empty weights, score across all enabled feeds with
// doc-frequency damping, exclude items older than MaxItemAgeHours, and honor
// the limit.
func TestGetTopRatedItems(t *testing.T) {
	setCfg(t, Config{ML: MLConfig{MaxItemAgeHours: 48}})
	resetFeedCache(t)
	setTokenWeights(t, map[string]float64{"golang": 1})

	if got := GetTopRatedItems(0); len(got) != 0 {
		t.Errorf("GetTopRatedItems(0) = %v, want empty", got)
	}
	if got := GetTopRatedItems(-3); len(got) != 0 {
		t.Errorf("GetTopRatedItems(-3) = %v, want empty", got)
	}

	// No learned weights means no items even when feeds have items.
	setTokenWeights(t, map[string]float64{})
	if got := GetTopRatedItems(5); len(got) != 0 {
		t.Errorf("GetTopRatedItems with empty weights = %v, want empty", got)
	}

	now := time.Now()
	setCfg(t, Config{
		Feeds: []FeedCategory{
			{Category: "tech", Sources: []FeedSource{{Name: "HN", URL: "http://127.0.0.1:1/hn"}}},
			{Category: "news", Sources: []FeedSource{{Name: "Paused", URL: "http://127.0.0.1:1/p", Disabled: true}}},
		},
		ML: MLConfig{MaxItemAgeHours: 48},
	})
	resetFeedCache(t)
	FeedCacheMu.Lock()
	FeedCache["tech:HN"] = &FeedCacheEntry{Items: []*FeedItem{
		{Title: "Golang release", Link: "http://e/a", PublishedAt: now.Add(-1 * time.Hour)},
		{Title: "Rust news", Link: "http://e/b", PublishedAt: now.Add(-2 * time.Hour)},
		{Title: "Golang release old", Link: "http://e/c", PublishedAt: now.Add(-100 * time.Hour)},
	}}
	FeedCache["news:Paused"] = &FeedCacheEntry{Items: []*FeedItem{
		{Title: "Golang release", Link: "http://e/d", PublishedAt: now.Add(-1 * time.Hour)},
	}}
	FeedCacheMu.Unlock()

	setTokenWeights(t, map[string]float64{"golang": 2, "rust": 1, "release": 0.5, "news": 0.5})

	// Each surviving title has every token at df == 1, so each token's
	// weight is damped by 1+sqrt(1) = 2: a = (2+0.5)/2 = 1.25,
	// b = (1+0.5)/2 = 0.75. Item c is older than MaxItemAgeHours and item d
	// lives in a disabled feed; both must be excluded.
	got := GetTopRatedItems(10)
	if len(got) != 2 {
		t.Fatalf("GetTopRatedItems(10) = %+v, want 2 items (a, b)", got)
	}
	if got[0].Link != "http://e/a" || math.Abs(got[0].Score-1.25) > 1e-9 {
		t.Errorf("top item = %+v, want a with score 1.25", got[0])
	}
	if got[1].Link != "http://e/b" || math.Abs(got[1].Score-0.75) > 1e-9 {
		t.Errorf("second item = %+v, want b with score 0.75", got[1])
	}

	// The limit truncates the ranked list.
	got = GetTopRatedItems(1)
	if len(got) != 1 || got[0].Link != "http://e/a" {
		t.Errorf("GetTopRatedItems(1) = %+v, want only a", got)
	}
}
