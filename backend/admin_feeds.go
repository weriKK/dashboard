package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ===== Admin feed management (add / edit / remove feed sources) =====

type AdminFeedSaveRequest struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	SiteURL  string `json:"siteUrl"`
	// OldName identifies the source being edited (for renames). Empty = add new.
	OldName string `json:"oldName"`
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
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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

	// Copy-on-write mutation; holds CfgMu, then FeedCacheMu (consistent order).
	CfgMu.Lock()
	defer CfgMu.Unlock()

	catIdx := -1
	for i, c := range Cfg.Feeds {
		if c.Category == req.Category {
			catIdx = i
			break
		}
	}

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
		oldCacheKey = fmt.Sprintf("%s:%s", req.Category, req.OldName)
	}

	newSource := FeedSource{Name: req.Name, URL: req.URL, Site: req.SiteURL}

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
		categories := append([]FeedCategory(nil), Cfg.Feeds...)
		categories[catIdx].Sources = sources
		Cfg.Feeds = categories
	}

	// Persist config
	if err := SaveConfigFile(); err != nil {
		log.Printf("Admin: failed to persist config after feed save: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Update the live cache
	newCacheKey := fmt.Sprintf("%s:%s", req.Category, req.Name)
	FeedCacheMu.Lock()
	if oldCacheKey != "" && oldCacheKey != newCacheKey {
		delete(FeedCache, oldCacheKey)
	}
	if _, exists := FeedCache[newCacheKey]; !exists {
		FeedCache[newCacheKey] = &FeedCacheEntry{
			Items:       []*FeedItem{},
			NextRefresh: time.Now(),
			Interval:    time.Duration(Cfg.Refresh.IntervalMinutes) * time.Minute,
		}
	}
	FeedCacheMu.Unlock()

	// Fetch immediately so the feed shows up without waiting for the worker tick
	go func() {
		FeedCacheMu.Lock()
		_, err := FetchFeed(context.Background(), newSource, req.Category)
		FeedCacheMu.Unlock()
		if err != nil {
			log.Printf("Admin: initial fetch failed for %s: %v", req.Name, err)
		}
	}()

	action := "added"
	if editing {
		action = "updated"
	}
	log.Printf("Admin: feed %s in category %s (%s)", action, req.Category, req.Name)
	writeAdminJSON(w, map[string]interface{}{"status": action, "category": req.Category, "source": req.Name})
}

// HandleAdminFeedDelete removes a feed source from the config and cache.
func HandleAdminFeedDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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

	catIdx := -1
	for i, c := range Cfg.Feeds {
		if c.Category == req.Category {
			catIdx = i
			break
		}
	}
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

	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	categories[catIdx].Sources = filtered
	Cfg.Feeds = categories

	if err := SaveConfigFile(); err != nil {
		log.Printf("Admin: failed to persist config after feed delete: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	cacheKey := fmt.Sprintf("%s:%s", req.Category, req.Name)
	FeedCacheMu.Lock()
	delete(FeedCache, cacheKey)
	FeedCacheMu.Unlock()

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
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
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

	catIdx := -1
	for i, c := range Cfg.Feeds {
		if c.Category == req.Category {
			catIdx = i
			break
		}
	}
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

	categories := append([]FeedCategory(nil), Cfg.Feeds...)
	categories[catIdx].Sources = sources
	Cfg.Feeds = categories

	if err := SaveConfigFile(); err != nil {
		log.Printf("Admin: failed to persist config after feed toggle: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	cacheKey := fmt.Sprintf("%s:%s", req.Category, req.Name)
	if req.Disabled {
		// Drop cached items immediately so stale content can't linger in memory
		FeedCacheMu.Lock()
		delete(FeedCache, cacheKey)
		FeedCacheMu.Unlock()
	} else {
		// Resumed: make sure a cache entry exists and fetch right away
		FeedCacheMu.Lock()
		if _, exists := FeedCache[cacheKey]; !exists {
			FeedCache[cacheKey] = &FeedCacheEntry{
				Items:       []*FeedItem{},
				NextRefresh: time.Now(),
				Interval:    time.Duration(Cfg.Refresh.IntervalMinutes) * time.Minute,
			}
		}
		FeedCacheMu.Unlock()

		go func() {
			FeedCacheMu.Lock()
			_, err := FetchFeed(context.Background(), toggled, req.Category)
			FeedCacheMu.Unlock()
			if err != nil {
				log.Printf("Admin: fetch after resume failed for %s: %v", req.Name, err)
			}
		}()
	}

	state := "paused"
	if !req.Disabled {
		state = "resumed"
	}
	log.Printf("Admin: feed %s in category %s (%s)", state, req.Category, req.Name)
	writeAdminJSON(w, map[string]interface{}{"status": state, "category": req.Category, "source": req.Name, "disabled": req.Disabled})
}
