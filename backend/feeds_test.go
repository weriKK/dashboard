package backend

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const testRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Test</title>
<item><title>%s</title><link>http://example.invalid/%s</link><pubDate>Mon, 02 Jan 2006 15:04:05 MST</pubDate></item>
</channel></rss>`

// TestFetchFeedNotGloballySerialized proves that fetching a slow feed no
// longer blocks fetches of other feeds: feed A is fetched asynchronously
// with a ~800ms server delay; once A's request is in flight, feed B is
// fetched synchronously and must complete well before A's delay elapses
// (which was impossible while a single global lock was held for the whole
// fetch). Both entries must end up in the cache with the right content.
func TestFetchFeedNotGloballySerialized(t *testing.T) {
	setCfg(t, Config{Refresh: RefreshConfig{IntervalMinutes: 10, MaxIntervalMinutes: 60}})
	resetFeedCache(t)

	const slowDelay = 800 * time.Millisecond
	slowRequested := make(chan struct{}, 1)

	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowRequested <- struct{}{}:
		default:
		}
		time.Sleep(slowDelay)
		fmt.Fprintf(w, testRSS, "Slow item", "slow-1")
	}))
	defer slowServer.Close()

	fastServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, testRSS, "Fast item", "fast-1")
	}))
	defer fastServer.Close()

	slowSource := FeedSource{Name: "SlowFeed", URL: slowServer.URL}
	fastSource := FeedSource{Name: "FastFeed", URL: fastServer.URL}

	start := time.Now()
	FetchFeedAsync("cat", slowSource, "test slow fetch failed")

	// Wait until A's request is actually in flight before starting B.
	select {
	case <-slowRequested:
	case <-time.After(2 * time.Second):
		t.Fatal("slow feed request never reached the server")
	}

	fastEntry, err := FetchFeed(context.Background(), fastSource, "cat")
	fastElapsed := time.Since(start)
	if err != nil {
		t.Fatalf("FetchFeed(fast) error: %v", err)
	}
	// B must finish long before A's 800ms delay elapses; a global lock
	// would have serialized B behind A (>= 800ms total).
	if fastElapsed >= slowDelay/2 {
		t.Errorf("fast feed took %v; expected well under %v (global serialization?)", fastElapsed, slowDelay/2)
	}
	if fastEntry == nil || len(fastEntry.Items) != 1 || fastEntry.Items[0].Title != "Fast item" {
		t.Errorf("fast entry = %+v, want one item titled %q", fastEntry, "Fast item")
	}

	// Wait for the async slow fetch to finish, then verify its entry.
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	slowKey := feedCacheKey("cat", "SlowFeed")
	for {
		select {
		case <-deadline:
			t.Fatal("async slow fetch did not complete within 3s")
		case <-ticker.C:
			FeedCacheMu.RLock()
			e := FeedCache[slowKey]
			done := e != nil && !e.LastFetch.IsZero()
			FeedCacheMu.RUnlock()
			if done {
				if len(e.Items) != 1 || e.Items[0].Title != "Slow item" {
					t.Errorf("slow entry items = %+v, want one item titled %q", e.Items, "Slow item")
				}
				return
			}
		}
	}
}

// TestGetFeedFetchMuPerFeed verifies per-feed fetch mutexes are shared per
// cache key (so concurrent fetches of the same feed serialize) and distinct
// across keys (so different feeds do not block each other).
func TestGetFeedFetchMuPerFeed(t *testing.T) {
	resetFeedCache(t)

	a1 := getFeedFetchMu(feedCacheKey("cat", "A"))
	a2 := getFeedFetchMu(feedCacheKey("cat", "A"))
	b := getFeedFetchMu(feedCacheKey("cat", "B"))
	if a1 != a2 {
		t.Error("same cache key must return the same mutex")
	}
	if a1 == b {
		t.Error("different cache keys must get different mutexes")
	}
}

// TestFetchFeedSwapsPointerNotMutates verifies FetchFeed publishes entries by
// swapping the map pointer: the pointer returned by a successful fetch is
// the pointer stored in FeedCache, and a second fetch replaces it with a new
// pointer rather than mutating the first entry in place.
func TestFetchFeedSwapsPointerNotMutates(t *testing.T) {
	setCfg(t, Config{Refresh: RefreshConfig{IntervalMinutes: 10, MaxIntervalMinutes: 60}})
	resetFeedCache(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, testRSS, "Item", "1")
	}))
	defer server.Close()
	source := FeedSource{Name: "Feed", URL: server.URL}

	first, err := FetchFeed(context.Background(), source, "cat")
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	FeedCacheMu.RLock()
	stored := FeedCache[feedCacheKey("cat", "Feed")]
	FeedCacheMu.RUnlock()
	if stored != first {
		t.Error("fetch must publish the entry it returns (pointer swap into the map)")
	}

	second, err := FetchFeed(context.Background(), source, "cat")
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if second == first {
		t.Error("second fetch must swap in a new entry pointer, not reuse the old one")
	}
}

// TestFeedSourceIntervalOverride verifies the per-source refresh interval
// override at entry-creation time: a source with IntervalMinutes set gets
// that entry interval, while 0 (or absent) falls back to the global
// Cfg.Refresh.IntervalMinutes.
func TestFeedSourceIntervalOverride(t *testing.T) {
	setCfg(t, Config{Refresh: RefreshConfig{IntervalMinutes: 10, MaxIntervalMinutes: 60}})
	resetFeedCache(t)

	override := FeedSource{Name: "Override", URL: "http://example.invalid/override", IntervalMinutes: 30}
	global := FeedSource{Name: "Global", URL: "http://example.invalid/global"}

	if got := newCacheEntry(override).Interval; got != 30*time.Minute {
		t.Errorf("override entry Interval = %v, want 30m", got)
	}
	if got := newCacheEntry(global).Interval; got != 10*time.Minute {
		t.Errorf("global entry Interval = %v, want 10m (global fallback)", got)
	}
}

// TestFetchFeedResetsToSourceIntervalOverride verifies FetchFeed resets the
// entry interval to the source's effective interval after a successful
// fetch: an override source ends up at its override, and a source without
// one at the global interval, even when the prior entry was backed off.
func TestFetchFeedResetsToSourceIntervalOverride(t *testing.T) {
	setCfg(t, Config{Refresh: RefreshConfig{IntervalMinutes: 10, MaxIntervalMinutes: 60}})
	resetFeedCache(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, testRSS, "Item", "1")
	}))
	defer server.Close()

	overrideSource := FeedSource{Name: "Override", URL: server.URL, IntervalMinutes: 45}
	globalSource := FeedSource{Name: "Global", URL: server.URL}

	// Pre-seed both entries with a backed-off interval to prove the fetch
	// reset replaces it rather than compounding on it.
	backedOff := 50 * time.Minute
	FeedCacheMu.Lock()
	FeedCache[feedCacheKey("cat", "Override")] = &FeedCacheEntry{Items: []*FeedItem{}, Interval: backedOff, NextRefresh: time.Now().Add(backedOff)}
	FeedCache[feedCacheKey("cat", "Global")] = &FeedCacheEntry{Items: []*FeedItem{}, Interval: backedOff, NextRefresh: time.Now().Add(backedOff)}
	FeedCacheMu.Unlock()

	entry, err := FetchFeed(context.Background(), overrideSource, "cat")
	if err != nil {
		t.Fatalf("fetch override source: %v", err)
	}
	if entry.Interval != 45*time.Minute {
		t.Errorf("override entry Interval = %v, want 45m", entry.Interval)
	}

	entry, err = FetchFeed(context.Background(), globalSource, "cat")
	if err != nil {
		t.Fatalf("fetch global source: %v", err)
	}
	if entry.Interval != 10*time.Minute {
		t.Errorf("global entry Interval = %v, want 10m (global fallback)", entry.Interval)
	}

	// The published cache entries must carry the same intervals.
	FeedCacheMu.RLock()
	defer FeedCacheMu.RUnlock()
	if e := FeedCache[feedCacheKey("cat", "Override")]; e == nil || e.Interval != 45*time.Minute {
		t.Errorf("cached override entry = %+v, want Interval 45m", e)
	}
	if e := FeedCache[feedCacheKey("cat", "Global")]; e == nil || e.Interval != 10*time.Minute {
		t.Errorf("cached global entry = %+v, want Interval 10m", e)
	}
}
