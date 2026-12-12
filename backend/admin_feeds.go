package backend

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// ===== Admin feed management (add / edit / remove feed sources) =====

// maxFeedIntervalMinutes is the largest allowed per-source refresh interval.
const maxFeedIntervalMinutes = 1440

// findCategoryIdx returns the index of the category with the given name, or
// -1 if none matches. Callers must hold CfgMu (read or write lock).
func findCategoryIdx(name string) int {
	for i, c := range Cfg.Feeds {
		if c.Category == name {
			return i
		}
	}
	return -1
}

// mutateCategory applies fn to the category at idx using copy-on-write: a
// fresh slice is copied, mutated, and assigned, so lock-free readers that
// snapshot Cfg.Feeds (without CfgMu) never observe partial updates. Callers
// must hold CfgMu's write lock (lock order: CfgMu before feed-cache locks).
func mutateCategory(idx int, fn func(*FeedCategory)) {
	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	fn(&categories[idx])
	Cfg.Feeds = categories
}

// persistConfigOr500 saves the config to disk; on failure it logs and writes
// the 500 response itself, returning false so the caller can return early.
// Callers must hold CfgMu (SaveConfigFile marshals the whole config).
func persistConfigOr500(w http.ResponseWriter, action string) bool {
	if err := SaveConfigFile(); err != nil {
		log.Printf("Admin: failed to persist config after feed %s: %v", action, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return false
	}
	return true
}

type AdminFeedSaveRequest struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	SiteURL  string `json:"siteUrl"`
	// OldName identifies the source being edited (for renames). Empty = add new.
	OldName string `json:"oldName"`
	// IntervalMinutes is an optional per-source refresh interval override;
	// 0 or absent means use the global refresh interval.
	IntervalMinutes int `json:"intervalMinutes"`
	// Color is only used when creating a new category.
	Color string `json:"color"`
}

type AdminFeedDeleteRequest struct {
	Category string `json:"category"`
	Name     string `json:"name"`
}

// HandleAdminFeedSave adds a new feed source or edits an existing one.
// Config changes are persisted to config.yaml and take effect immediately.
func HandleAdminFeedSave(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var req AdminFeedSaveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	req.Category = strings.TrimSpace(req.Category)
	req.Name = strings.TrimSpace(req.Name)
	req.URL = strings.TrimSpace(req.URL)
	req.SiteURL = strings.TrimSpace(req.SiteURL)
	req.OldName = strings.TrimSpace(req.OldName)

	if req.Category == "" || req.Name == "" || req.URL == "" {
		http.Error(w, "category, name and url are required", http.StatusBadRequest)
		return
	}
	parsed, err := url.ParseRequestURI(req.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		http.Error(w, "url must be a valid http(s) URL", http.StatusBadRequest)
		return
	}
	if req.IntervalMinutes != 0 && (req.IntervalMinutes < 1 || req.IntervalMinutes > maxFeedIntervalMinutes) {
		http.Error(w, fmt.Sprintf("intervalMinutes must be 0 (global default) or between 1 and %d", maxFeedIntervalMinutes), http.StatusBadRequest)
		return
	}

	// Copy-on-write mutation; holds CfgMu, then the feed-cache locks
	// (consistent order: CfgMu before feedFetchMu/FeedCacheMu).
	CfgMu.Lock()
	defer CfgMu.Unlock()

	catIdx := findCategoryIdx(req.Category)

	editing := req.OldName != ""
	if editing && catIdx == -1 {
		http.Error(w, fmt.Sprintf("category %q not found", req.Category), http.StatusNotFound)
		return
	}

	// Duplicate name check within the category (ignoring the source being edited)
	if catIdx != -1 {
		for _, s := range Cfg.Feeds[catIdx].Sources {
			if s.Name == req.Name && s.Name != req.OldName {
				http.Error(w, fmt.Sprintf("feed %q already exists in category %q", req.Name, req.Category), http.StatusConflict)
				return
			}
		}
	}

	oldCacheKey := ""
	if editing {
		oldCacheKey = feedCacheKey(req.Category, req.OldName)
	}

	newSource := FeedSource{Name: req.Name, URL: req.URL, Site: req.SiteURL, IntervalMinutes: req.IntervalMinutes}

	if catIdx == -1 {
		// Create new category
		color := strings.TrimSpace(req.Color)
		if color == "" {
			color = "#4ba6cd"
		}
		Cfg.Feeds = append(Cfg.Feeds, FeedCategory{
			Category: req.Category,
			Color:    color,
			Sources:  []FeedSource{newSource},
		})
	} else {
		// Replace sources slice copy-on-write
		cat := Cfg.Feeds[catIdx]
		sources := append([]FeedSource(nil), cat.Sources...)
		if editing {
			found := false
			for i, s := range sources {
				if s.Name == req.OldName {
					// Preserve the paused state across edits
					newSource.Disabled = s.Disabled
					sources[i] = newSource
					found = true
					break
				}
			}
			if !found {
				http.Error(w, fmt.Sprintf("feed %q not found in category %q", req.OldName, req.Category), http.StatusNotFound)
				return
			}
		} else {
			sources = append(sources, newSource)
		}
		mutateCategory(catIdx, func(c *FeedCategory) { c.Sources = sources })
	}

	// Persist config
	if !persistConfigOr500(w, "save") {
		return
	}

	// Update the live cache. Take the per-feed fetch locks for the old and
	// new keys (old first) so an in-flight fetch of either feed finishes and
	// its cache write lands before we mutate the map, preventing a fetch from
	// resurrecting a deleted entry. Lock order matches CfgMu-first ordering;
	// fetches only ever hold one feed lock, so old-then-new cannot deadlock.
	newCacheKey := feedCacheKey(req.Category, req.Name)
	fetchMus := []*sync.Mutex{}
	if oldCacheKey != "" && oldCacheKey != newCacheKey {
		fetchMus = append(fetchMus, getFeedFetchMu(oldCacheKey))
	}
	fetchMus = append(fetchMus, getFeedFetchMu(newCacheKey))
	for _, m := range fetchMus {
		m.Lock()
	}
	FeedCacheMu.Lock()
	if oldCacheKey != "" && oldCacheKey != newCacheKey {
		delete(FeedCache, oldCacheKey)
	}
	if _, exists := FeedCache[newCacheKey]; !exists {
		FeedCache[newCacheKey] = newCacheEntry(newSource)
	}
	FeedCacheMu.Unlock()
	for i := len(fetchMus) - 1; i >= 0; i-- {
		fetchMus[i].Unlock()
	}

	// Fetch immediately so the feed shows up without waiting for the worker tick
	FetchFeedAsync(req.Category, newSource, fmt.Sprintf("Admin: initial fetch failed for %s", req.Name))

	action := "added"
	if editing {
		action = "updated"
	}
	log.Printf("Admin: feed %s in category %s (%s)", action, req.Category, req.Name)
	writeAdminJSON(w, map[string]interface{}{"status": action, "category": req.Category, "source": req.Name})
}

// HandleAdminFeedDelete removes a feed source from the config and cache.
func HandleAdminFeedDelete(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var req AdminFeedDeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	req.Category = strings.TrimSpace(req.Category)
	req.Name = strings.TrimSpace(req.Name)
	if req.Category == "" || req.Name == "" {
		http.Error(w, "category and name are required", http.StatusBadRequest)
		return
	}

	CfgMu.Lock()
	defer CfgMu.Unlock()

	catIdx := findCategoryIdx(req.Category)
	if catIdx == -1 {
		http.Error(w, fmt.Sprintf("category %q not found", req.Category), http.StatusNotFound)
		return
	}

	cat := Cfg.Feeds[catIdx]
	sources := append([]FeedSource(nil), cat.Sources...)
	found := false
	filtered := make([]FeedSource, 0, len(sources))
	for _, s := range sources {
		if s.Name == req.Name {
			found = true
			continue
		}
		filtered = append(filtered, s)
	}
	if !found {
		http.Error(w, fmt.Sprintf("feed %q not found in category %q", req.Name, req.Category), http.StatusNotFound)
		return
	}

	mutateCategory(catIdx, func(c *FeedCategory) { c.Sources = filtered })

	if !persistConfigOr500(w, "delete") {
		return
	}

	cacheKey := feedCacheKey(req.Category, req.Name)
	// Hold this feed's fetch lock so an in-flight fetch completes (and its
	// cache write lands) before we delete the entry, so it can't be
	// resurrected by the fetch's final pointer swap.
	fetchMu := getFeedFetchMu(cacheKey)
	fetchMu.Lock()
	FeedCacheMu.Lock()
	delete(FeedCache, cacheKey)
	FeedCacheMu.Unlock()
	fetchMu.Unlock()

	log.Printf("Admin: feed removed from category %s (%s)", req.Category, req.Name)
	writeAdminJSON(w, map[string]interface{}{"status": "removed", "category": req.Category, "source": req.Name})
}

type AdminFeedToggleRequest struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}

// HandleAdminFeedToggle pauses or resumes a feed source.
// Paused feeds stay in config.yaml but are not fetched and hidden from the dashboard.
func HandleAdminFeedToggle(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var req AdminFeedToggleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	req.Category = strings.TrimSpace(req.Category)
	req.Name = strings.TrimSpace(req.Name)
	if req.Category == "" || req.Name == "" {
		http.Error(w, "category and name are required", http.StatusBadRequest)
		return
	}

	CfgMu.Lock()
	defer CfgMu.Unlock()

	catIdx := findCategoryIdx(req.Category)
	if catIdx == -1 {
		http.Error(w, fmt.Sprintf("category %q not found", req.Category), http.StatusNotFound)
		return
	}

	cat := Cfg.Feeds[catIdx]
	sources := append([]FeedSource(nil), cat.Sources...)
	found := false
	var toggled FeedSource
	for i := range sources {
		if sources[i].Name == req.Name {
			sources[i].Disabled = req.Disabled
			toggled = sources[i]
			found = true
			break
		}
	}
	if !found {
		http.Error(w, fmt.Sprintf("feed %q not found in category %q", req.Name, req.Category), http.StatusNotFound)
		return
	}

	mutateCategory(catIdx, func(c *FeedCategory) { c.Sources = sources })

	if !persistConfigOr500(w, "toggle") {
		return
	}

	cacheKey := feedCacheKey(req.Category, req.Name)
	if req.Disabled {
		// Drop cached items immediately so stale content can't linger in
		// memory. Hold the feed's fetch lock so an in-flight fetch can't
		// re-publish the entry after the delete.
		fetchMu := getFeedFetchMu(cacheKey)
		fetchMu.Lock()
		FeedCacheMu.Lock()
		delete(FeedCache, cacheKey)
		FeedCacheMu.Unlock()
		fetchMu.Unlock()
	} else {
		// Resumed: make sure a cache entry exists and fetch right away
		getOrCreateCacheEntry(cacheKey, toggled)

		FetchFeedAsync(req.Category, toggled, fmt.Sprintf("Admin: fetch after resume failed for %s", req.Name))
	}

	state := "paused"
	if !req.Disabled {
		state = "resumed"
	}
	log.Printf("Admin: feed %s in category %s (%s)", state, req.Category, req.Name)
	writeAdminJSON(w, map[string]interface{}{"status": state, "category": req.Category, "source": req.Name, "disabled": req.Disabled})
}
