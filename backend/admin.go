package backend

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"runtime"
	"time"
)

// serverStartTime is used for the admin console uptime display
var serverStartTime = time.Now()

// ===== Admin API response types =====

type AdminStatusResponse struct {
	Server  AdminServerInfo  `json:"server"`
	Feeds   []AdminFeedInfo  `json:"feeds"`
	ML      AdminMLInfo      `json:"ml"`
	DB      AdminDBInfo      `json:"db"`
	Runtime AdminRuntimeInfo `json:"runtime"`
}

type AdminServerInfo struct {
	Version        string `json:"version"`
	Port           int    `json:"port"`
	StartTime      string `json:"startTime"`
	UptimeSeconds  int64  `json:"uptimeSeconds"`
	AuthConfigured bool   `json:"authConfigured"`
}

type AdminFeedInfo struct {
	Category        string `json:"category"`
	Color           string `json:"color"`
	Source          string `json:"source"`
	SiteURL         string `json:"siteUrl"`
	URL             string `json:"url"`
	ItemCount       int    `json:"itemCount"`
	LastFetch       string `json:"lastFetch"`
	NextRefresh     string `json:"nextRefresh"`
	IntervalMinutes int    `json:"intervalMinutes"`
	// IntervalOverride is the configured per-source refresh interval
	// override in minutes (0 = uses the global refresh interval).
	IntervalOverride  int    `json:"intervalOverride"`
	HasETag           bool   `json:"hasETag"`
	LastError         string `json:"lastError"`
	ConsecutiveErrors int    `json:"consecutiveErrors"`
	Disabled          bool   `json:"disabled"`
}

type AdminTokenWeight struct {
	Token  string  `json:"token"`
	Weight float64 `json:"weight"`
}

type AdminMLInfo struct {
	TokenCount       int                `json:"tokenCount"`
	TopTokens        []AdminTokenWeight `json:"topTokens"`
	MaxItemAgeHours  int                `json:"maxItemAgeHours"`
	ClickWeight      float64            `json:"clickWeight"`
	TokenDecayPerDay float64            `json:"tokenDecayPerDay"`
	RetentionDays    int                `json:"retentionDays"`
	DBPath           string             `json:"dbPath"`
}

type AdminClickEvent struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Source    string `json:"source"`
	Category  string `json:"category"`
	ClickedAt string `json:"clickedAt"`
}

type AdminDBInfo struct {
	ClickEventCount int64             `json:"clickEventCount"`
	RecentClicks    []AdminClickEvent `json:"recentClicks"`
}

type AdminRuntimeInfo struct {
	GoVersion    string `json:"goVersion"`
	NumGoroutine int    `json:"numGoroutine"`
	NumCPU       int    `json:"numCPU"`
}

// HandleAdminStatus returns a snapshot of all internal state for the admin console.
// Protected by HMAC middleware in main.go.
func HandleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	resp := AdminStatusResponse{
		Server: AdminServerInfo{
			Version:        AppVersion,
			Port:           Cfg.Server.Port,
			StartTime:      serverStartTime.UTC().Format(time.RFC3339),
			UptimeSeconds:  int64(time.Since(serverStartTime).Seconds()),
			AuthConfigured: hasPasskeys(),
		},
		Feeds: getAdminFeedInfos(),
		ML:    getAdminMLInfo(),
		DB:    getAdminDBInfo(),
		Runtime: AdminRuntimeInfo{
			GoVersion:    runtime.Version(),
			NumGoroutine: runtime.NumGoroutine(),
			NumCPU:       runtime.NumCPU(),
		},
	}

	writeAdminJSON(w, resp)
}

func getAdminFeedInfos() []AdminFeedInfo {
	// Snapshot config first (lock order: CfgMu before feed-cache locks).
	CfgMu.RLock()
	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	CfgMu.RUnlock()

	// Short-held map lock; entries are immutable snapshots, so field reads
	// under the RLock are safe and contain no I/O.
	FeedCacheMu.RLock()
	defer FeedCacheMu.RUnlock()

	infos := make([]AdminFeedInfo, 0)
	for _, category := range categories {
		for _, source := range category.Sources {
			cacheKey := feedCacheKey(category.Category, source.Name)
			info := AdminFeedInfo{
				Category:         category.Category,
				Color:            category.Color,
				Source:           source.Name,
				SiteURL:          source.Site,
				URL:              source.URL,
				Disabled:         source.Disabled,
				IntervalOverride: source.IntervalMinutes,
			}
			if entry, ok := FeedCache[cacheKey]; ok {
				info.ItemCount = len(entry.Items)
				if !entry.LastFetch.IsZero() {
					info.LastFetch = entry.LastFetch.UTC().Format(time.RFC3339)
				}
				if !entry.NextRefresh.IsZero() {
					info.NextRefresh = entry.NextRefresh.UTC().Format(time.RFC3339)
				}
				info.IntervalMinutes = int(entry.Interval.Minutes())
				info.HasETag = entry.ETag != ""
				info.LastError = entry.LastError
				info.ConsecutiveErrors = entry.ConsecutiveErrors
			}
			infos = append(infos, info)
		}
	}
	return infos
}

func getAdminMLInfo() AdminMLInfo {
	info := AdminMLInfo{
		MaxItemAgeHours:  Cfg.ML.MaxItemAgeHours,
		ClickWeight:      Cfg.ML.ClickWeight,
		TokenDecayPerDay: Cfg.ML.TokenDecayPerDay,
		RetentionDays:    Cfg.ML.RetentionDays,
		DBPath:           Cfg.ML.DBPath,
	}

	TokenWeightMu.RLock()
	info.TokenCount = len(TokenWeights)
	info.TopTokens = TopTokens(25)
	TokenWeightMu.RUnlock()

	return info
}

func getAdminDBInfo() AdminDBInfo {
	info := AdminDBInfo{}
	if n, err := CountClickEvents(); err == nil {
		info.ClickEventCount = n
	}
	if events, err := RecentClickEvents(20); err == nil {
		info.RecentClicks = events
	}
	return info
}

// ===== Admin actions =====

type AdminRefreshRequest struct {
	Category string `json:"category"`
	Source   string `json:"source"`
}

// HandleAdminRefresh triggers an immediate feed refresh (single feed or all).
// The fetch happens in the background; the endpoint returns immediately.
func HandleAdminRefresh(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var req AdminRefreshRequest
	// Body is optional (refresh all)
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}
	}

	// Snapshot config first (lock order: CfgMu before feed-cache locks).
	// FetchFeedAsync takes only per-feed locks, so no global lock is needed
	// here.
	CfgMu.RLock()
	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	CfgMu.RUnlock()

	refreshed := 0
	for _, category := range categories {
		for _, source := range category.Sources {
			if source.Disabled {
				continue // paused feeds are not refreshed
			}
			if req.Source != "" && source.Name != req.Source {
				continue
			}
			if req.Category != "" && category.Category != req.Category {
				continue
			}
			refreshed++
			FetchFeedAsync(category.Category, source, fmt.Sprintf("Admin refresh failed for %s", source.Name))
		}
	}

	writeAdminJSON(w, map[string]interface{}{"status": "refresh triggered", "feeds": refreshed})
}

// HandleAdminMLReset clears all learned token weights (DB + memory)
func HandleAdminMLReset(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if err := ResetTokenWeights(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("Admin: token weights reset")
	writeAdminJSON(w, map[string]string{"status": "token weights reset"})
}

// HandleAdminMLPrune removes click events older than the retention window
func HandleAdminMLPrune(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if err := PruneOldEvents(Cfg.ML.RetentionDays); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("Admin: pruned old click events")
	writeAdminJSON(w, map[string]string{"status": "pruned"})
}

// HandleAdminMLDecay applies token weight decay immediately
func HandleAdminMLDecay(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if err := ApplyTokenDecay(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("Admin: applied token decay")
	writeAdminJSON(w, map[string]string{"status": "decay applied"})
}

func writeAdminJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Cache-Control", "no-store")
	writeAuthJSON(w, http.StatusOK, v)
}
