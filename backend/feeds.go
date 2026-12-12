package backend

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
)

var (
	defaultFeedClient = &http.Client{Timeout: feedClientTimeout}
	redditFeedClient  = &http.Client{
		Timeout: feedClientTimeout,
		Transport: &http.Transport{
			ForceAttemptHTTP2: false,
			TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		},
	}
)

// feedClientTimeout caps a single feed HTTP request.
const feedClientTimeout = 20 * time.Second

// feedRetryBackoffs are the sleeps between fetch attempts inside FetchFeed.
var feedRetryBackoffs = []time.Duration{1 * time.Second, 3 * time.Second, 9 * time.Second}

// appCtx is the context that background feed fetches derive from. It defaults
// to context.Background(); main wires the shutdown-aware signal context in via
// SetAppContext before starting workers, so SIGINT/SIGTERM aborts in-flight
// background fetches instead of leaving them running past shutdown.
var appCtx = context.Background()

// SetAppContext sets the context that background feed fetches derive from.
// Call once at startup, before workers and the HTTP server start.
func SetAppContext(ctx context.Context) { appCtx = ctx }

func isRedditFeedURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	return strings.HasSuffix(strings.ToLower(parsed.Hostname()), "reddit.com")
}

// feedCacheKey builds the FeedCache map key for a source. The order is
// always (category, source name).
func feedCacheKey(category, source string) string {
	return fmt.Sprintf("%s:%s", category, source)
}

// effectiveIntervalMinutes returns the refresh interval for a source in
// minutes: the per-source override when set (> 0), otherwise the global
// Cfg.Refresh.IntervalMinutes.
func effectiveIntervalMinutes(source FeedSource) int {
	if source.IntervalMinutes > 0 {
		return source.IntervalMinutes
	}
	return Cfg.Refresh.IntervalMinutes
}

// newCacheEntry creates an empty cache entry with the source's effective
// refresh interval. Callers must hold FeedCacheMu when inserting it into
// FeedCache (use storeCacheEntry).
func newCacheEntry(source FeedSource) *FeedCacheEntry {
	return &FeedCacheEntry{
		Items:       []*FeedItem{},
		NextRefresh: time.Now(),
		Interval:    time.Duration(effectiveIntervalMinutes(source)) * time.Minute,
	}
}

// getFeedFetchMu returns the per-feed fetch mutex for cacheKey, creating it
// on first use. Holding it serializes fetches of one feed only; it must be
// acquired after CfgMu (if held) and never while holding FeedCacheMu.
func getFeedFetchMu(cacheKey string) *sync.Mutex {
	FeedCacheMu.Lock()
	defer FeedCacheMu.Unlock()
	if feedFetchMu == nil {
		feedFetchMu = make(map[string]*sync.Mutex)
	}
	mu, ok := feedFetchMu[cacheKey]
	if !ok {
		mu = &sync.Mutex{}
		feedFetchMu[cacheKey] = mu
	}
	return mu
}

// storeCacheEntry publishes a fully built entry by swapping the map pointer
// under the short-held FeedCacheMu. Readers grab the pointer and then read
// entry fields lock-free; entries are never mutated in place after publish.
func storeCacheEntry(cacheKey string, entry *FeedCacheEntry) {
	FeedCacheMu.Lock()
	FeedCache[cacheKey] = entry
	FeedCacheMu.Unlock()
}

// getOrCreateCacheEntry returns the entry for cacheKey, defensively creating
// it (with the source's effective interval) when it is missing (e.g. the feed
// was paused/deleted via admin between a config snapshot and this lookup).
func getOrCreateCacheEntry(cacheKey string, source FeedSource) *FeedCacheEntry {
	FeedCacheMu.RLock()
	entry := FeedCache[cacheKey]
	FeedCacheMu.RUnlock()
	if entry == nil {
		entry = newCacheEntry(source)
		storeCacheEntry(cacheKey, entry)
	}
	return entry
}

// FetchFeedAsync fetches a single feed in a background goroutine; the fetch
// runs under the feed's own feedFetchMu entry lock, so a slow feed blocks
// only its own re-fetches, not other feeds or dashboard reads. failMsg is
// the pre-formatted message prefix logged when the fetch fails (the error is
// appended as ": %v"), preserving the distinct log wording per call site.
func FetchFeedAsync(category string, source FeedSource, failMsg string) {
	go func() {
		fetchMu := getFeedFetchMu(feedCacheKey(category, source.Name))
		fetchMu.Lock()
		entry, err := FetchFeed(appCtx, source, category)
		fetchMu.Unlock()
		itemCount := 0
		if entry != nil {
			itemCount = len(entry.Items)
		}
		MetricsFeedFetch(err == nil, itemCount)
		if err != nil {
			log.Printf("%s: %v", failMsg, err)
		}
	}()
}

// FetchFeed retrieves and parses an RSS feed with conditional request
// headers and retries. The caller must hold the feed's per-feed fetch mutex
// (getFeedFetchMu(cacheKey)) so concurrent fetches of the SAME feed
// serialize; different feeds fetch concurrently.
//
// Concurrency model: pointer swap. FeedCache entries are immutable once
// published — this function copies the current entry, mutates only the copy
// across retries, and publishes it by swapping the map pointer under the
// short-held FeedCacheMu. Readers (GetAllFeeds, getAdminFeedInfos) grab the
// pointer under FeedCacheMu and read fields without further locking, because
// nothing ever mutates a published entry in place (which also keeps ETag,
// LastModified, NextRefresh, and Items race-free for readers).
func FetchFeed(ctx context.Context, source FeedSource, category string) (*FeedCacheEntry, error) {
	cacheKey := feedCacheKey(category, source.Name)
	entry := getOrCreateCacheEntry(cacheKey, source)
	// Work on a private copy; the published entry is never mutated in place.
	work := *entry
	client := defaultFeedClient
	if isRedditFeedURL(source.URL) {
		client = redditFeedClient
	}

	backoffs := feedRetryBackoffs

	var lastErr error
	for attempt := 0; attempt < len(backoffs); attempt++ {
		req, err := http.NewRequestWithContext(ctx, "GET", source.URL, nil)
		if err != nil {
			storeCacheEntry(cacheKey, &work)
			return &work, err
		}

		// Add conditional request headers for bandwidth efficiency
		if work.ETag != "" {
			req.Header.Set("If-None-Match", work.ETag)
		}
		if work.LastModified != "" {
			req.Header.Set("If-Modified-Since", work.LastModified)
		}

		// Browser-like user agent to reduce blocks
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")
		req.Header.Set("Accept", "application/atom+xml,application/rss+xml,application/xml,text/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if attempt < len(backoffs)-1 {
				time.Sleep(backoffs[attempt])
				continue
			}
			storeCacheEntry(cacheKey, &work)
			return &work, lastErr
		}

		// Ensure body closed per attempt
		func() {
			defer resp.Body.Close()

			// Handle 304 Not Modified
			if resp.StatusCode == http.StatusNotModified {
				newInterval := time.Duration(float64(work.Interval) * Cfg.Refresh.NotModifiedBackoffMultiplier)
				maxInterval := time.Duration(Cfg.Refresh.MaxIntervalMinutes) * time.Minute
				if newInterval > maxInterval {
					newInterval = maxInterval
				}
				work.Interval = newInterval
				work.NextRefresh = time.Now().Add(newInterval)
				lastErr = nil
				return
			}

			// Non-200 is treated as failure
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				lastErr = fmt.Errorf("unexpected status %d from %s", resp.StatusCode, source.URL)
				return
			}

			// Reset to the source's effective interval on successful fetch
			work.Interval = time.Duration(effectiveIntervalMinutes(source)) * time.Minute

			// Update cache headers
			if etag := resp.Header.Get("ETag"); etag != "" {
				work.ETag = etag
			}
			if lastMod := resp.Header.Get("Last-Modified"); lastMod != "" {
				work.LastModified = lastMod
			}

			// Parse feed with gofeed (handles RSS, Atom, and other formats)
			fp := gofeed.NewParser()
			parsedFeed, err := fp.Parse(resp.Body)
			if err != nil {
				lastErr = fmt.Errorf("error parsing feed: %w", err)
				return
			}

			items := []*FeedItem{}
			for _, item := range parsedFeed.Items {
				if item == nil {
					continue
				}

				pubTime := time.Now()
				if item.PublishedParsed != nil {
					pubTime = *item.PublishedParsed
				}

				items = append(items, &FeedItem{
					Title:       item.Title,
					Link:        item.Link,
					PublishedAt: pubTime,
				})
			}

			if len(items) == 0 {
				log.Printf("Warning: No items parsed from %s (%s)", source.Name, source.URL)
			} else {
				log.Printf("Parsed %d items from %s", len(items), source.Name)
			}

			// Sort by published date, newest first
			sort.Slice(items, func(i, j int) bool {
				return items[i].PublishedAt.After(items[j].PublishedAt)
			})

			work.Items = items
			work.LastFetch = time.Now()
			work.NextRefresh = time.Now().Add(work.Interval)
			work.LastError = ""
			work.ConsecutiveErrors = 0
			lastErr = nil
		}()

		if lastErr == nil {
			storeCacheEntry(cacheKey, &work)
			return &work, nil
		}

		if attempt < len(backoffs)-1 {
			time.Sleep(backoffs[attempt])
		}
	}

	// If we exhausted retries, push next refresh back slightly and return last error
	if work.NextRefresh.Before(time.Now().Add(work.Interval)) {
		work.NextRefresh = time.Now().Add(work.Interval)
	}

	if lastErr != nil {
		work.LastError = lastErr.Error()
		work.ConsecutiveErrors++
	}

	storeCacheEntry(cacheKey, &work)
	return &work, lastErr
}

// RefreshFeedsWorker continuously refreshes feeds according to their schedule
func RefreshFeedsWorker(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			// Snapshot under RLock; mutations replace slices copy-on-write
			CfgMu.RLock()
			categories := append([]FeedCategory(nil), Cfg.Feeds...)
			CfgMu.RUnlock()
			for _, category := range categories {
				for _, source := range category.Sources {
					if source.Disabled {
						continue
					}
					cacheKey := feedCacheKey(category.Category, source.Name)

					// Serialize only this feed's fetch; other feeds and readers
					// are unaffected while it runs.
					fetchMu := getFeedFetchMu(cacheKey)
					fetchMu.Lock()
					// Entry may have been removed (e.g. feed paused/deleted via
					// admin before this snapshot); recreate it defensively.
					entry := getOrCreateCacheEntry(cacheKey, source)
					due := now.After(entry.NextRefresh)
					var err error
					if due {
						log.Printf("Refreshing feed: %s:%s", category.Category, source.Name)
						_, err = FetchFeed(ctx, source, category.Category)
					}
					fetchMu.Unlock()
					if err != nil {
						log.Printf("Error fetching %s: %v", source.Name, err)
					}
				}
			}
		}
	}
}

// GetAllFeeds retrieves all available feeds grouped by source
func GetAllFeeds() []FeedGroup {
	var result []FeedGroup

	// Snapshot config first (lock order: CfgMu before FeedCacheMu).
	CfgMu.RLock()
	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	CfgMu.RUnlock()

	FeedCacheMu.RLock()
	defer FeedCacheMu.RUnlock()

	for _, category := range categories {
		for _, source := range category.Sources {
			if source.Disabled {
				continue // paused feeds are hidden from the dashboard
			}
			cacheKey := feedCacheKey(category.Category, source.Name)
			group := FeedGroup{Source: source.Name, Category: category.Category, Color: category.Color, SiteURL: source.Site, Items: []FeedItem{}}

			if entry, ok := FeedCache[cacheKey]; ok {
				for _, item := range entry.Items {
					group.Items = append(group.Items, *item)
				}
			}

			// Sort by date, newest first
			sort.Slice(group.Items, func(i, j int) bool {
				return group.Items[i].PublishedAt.After(group.Items[j].PublishedAt)
			})

			result = append(result, group)
		}
	}

	return result
}
