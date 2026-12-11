package backend

import (
	"sync"
	"time"
)

// Config structures
type Config struct {
	Server  ServerConfig   `yaml:"server"`
	Feeds   []FeedCategory `yaml:"feeds"`
	Refresh RefreshConfig  `yaml:"refresh"`
	ML      MLConfig       `yaml:"ml"`
}

type ServerConfig struct {
	Port int `yaml:"port"`
	// RPOrigins is the allowlist of origins (e.g. "https://example.com")
	// that WebAuthn ceremonies may run on. Defaults to http://localhost:8080
	// for local development.
	RPOrigins []string `yaml:"rpOrigins,omitempty"`
}

type FeedCategory struct {
	Category string       `yaml:"category"`
	Color    string       `yaml:"color"`
	Sources  []FeedSource `yaml:"sources"`
}

type FeedSource struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
	Site string `yaml:"siteUrl" json:"siteUrl"`
	// IntervalMinutes is an optional per-source refresh interval override;
	// 0 or absent means use the global Cfg.Refresh.IntervalMinutes.
	IntervalMinutes int `yaml:"intervalMinutes,omitempty"`
	// Disabled marks a feed as temporarily paused: it stays in the config,
	// but is neither fetched by the backend nor shown on the dashboard.
	Disabled bool `yaml:"disabled,omitempty"`
}

type RefreshConfig struct {
	IntervalMinutes              int     `yaml:"intervalMinutes"`
	NotModifiedBackoffMultiplier float64 `yaml:"notModifiedBackoffMultiplier"`
	MaxIntervalMinutes           int     `yaml:"maxIntervalMinutes"`
}

type MLConfig struct {
	MaxItemAgeHours  int     `yaml:"maxItemAgeHours"`
	ClickWeight      float64 `yaml:"clickWeight"`
	TokenDecayPerDay float64 `yaml:"tokenDecayPerDay"`
	DBPath           string  `yaml:"dbPath"`
	RetentionDays    int     `yaml:"retentionDays"`
}

// Domain models
type FeedItem struct {
	Title       string    `json:"title"`
	Link        string    `json:"link"`
	PublishedAt time.Time `json:"publishedAt"`
}

// FeedGroup represents a single feed source and its items
type FeedGroup struct {
	Source   string     `json:"source"`
	Category string     `json:"category"`
	Color    string     `json:"color"`
	SiteURL  string     `json:"siteUrl"`
	Items    []FeedItem `json:"items"`
}

type TopRatedItem struct {
	Link  string  `json:"link"`
	Score float64 `json:"score"`
}

type APIResponse struct {
	Feeds    []FeedGroup    `json:"feeds"`
	TopRated []TopRatedItem `json:"topRated"`
	Version  string         `json:"version,omitempty"`
}

type ClickFeedback struct {
	ItemKey   string    `json:"itemKey"`
	ItemTitle string    `json:"itemTitle"`
	ItemLink  string    `json:"itemLink"`
	Source    string    `json:"source"`
	Category  string    `json:"category"`
	Timestamp time.Time `json:"timestamp"`
}

// FeedCacheEntry tracks cached feed data
type FeedCacheEntry struct {
	Items        []*FeedItem
	ETag         string
	LastModified string
	LastFetch    time.Time
	NextRefresh  time.Time
	Interval     time.Duration

	// LastError holds the most recent fetch error message (empty when healthy)
	LastError string
	// ConsecutiveErrors counts fetch failures since the last successful fetch
	ConsecutiveErrors int
}

// Global state
var (
	// FeedCache maps feedCacheKey to a feed's cached entry. Entries are
	// immutable snapshots: fetches build a new *FeedCacheEntry and swap the
	// pointer in under FeedCacheMu, so a reader that grabs the pointer may
	// read its fields without any further locking.
	FeedCache map[string]*FeedCacheEntry
	// FeedCacheMu guards FeedCache and feedFetchMu STRUCTURE only: map
	// insert, lookup, delete, and entry pointer swaps. It is a short-held
	// lock and must never be held across network I/O or while waiting on a
	// feedFetchMu entry lock.
	FeedCacheMu sync.RWMutex
	// feedFetchMu holds one mutex per feed cache key, serializing fetches of
	// the same feed (FetchFeedAsync, RefreshFeedsWorker, admin edits hold it
	// for the duration of a single feed's fetch+cache-update). Guarded by
	// FeedCacheMu; use getFeedFetchMu to obtain one.
	feedFetchMu map[string]*sync.Mutex

	Cfg Config
	// CfgMu guards Cfg against concurrent admin mutations (copy-on-write).
	// Lock ordering: always acquire CfgMu before FeedCacheMu or a
	// feedFetchMu entry lock; never take CfgMu while holding either.
	CfgMu      sync.RWMutex
	AppVersion string
)
