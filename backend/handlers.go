package backend

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// requireMethod writes a 405 response and returns false when the request
// method is not method, so call sites read: if !requireMethod(...) { return }.
func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

// topRatedDashboardLimit controls how many globally ranked candidates are sent
// to the frontend for TOP badge mapping.
//
// Why this is intentionally larger than the visible TOP badge count:
//   - The frontend only highlights a small number of visible items (currently 3).
//   - Many highest-ranked items can be "hidden" from view because each feed column
//     is truncated by user-selected item count.
//   - Sending a larger candidate pool lets the frontend skip hidden links and still
//     find enough visible matches to fill the badge quota.
const topRatedDashboardLimit = 25

// HandleHealthz is a cheap liveness probe: always 200, no auth, no rate
// limit, and no feed/DB checks so it stays safe for frequent polling.
func HandleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// HandleDashboard returns the complete dashboard data
func HandleDashboard(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	feeds := GetAllFeeds()
	topRated := GetTopRatedItems(topRatedDashboardLimit)

	response := APIResponse{
		Feeds:    feeds,
		TopRated: topRated,
		Version:  AppVersion,
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache, max-age=60")
	json.NewEncoder(w).Encode(response)
}

// HandleClickFeedback records user click feedback for ML training
func HandleClickFeedback(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var feedback ClickFeedback
	if err := json.NewDecoder(r.Body).Decode(&feedback); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	feedback.Timestamp = time.Now()

	// Build a stable identity key: prefer link, fall back to title
	if feedback.ItemLink != "" {
		feedback.ItemKey = feedback.ItemLink
	} else {
		feedback.ItemKey = feedback.ItemTitle
	}

	if err := SaveClickEvent(feedback); err != nil {
		log.Printf("Failed to persist click feedback: %v", err)
	} else {
		MetricsClick(true)
	}

	log.Printf("Recorded click feedback: %s", feedback.ItemTitle)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
}

// HandleFrontend serves the frontend HTML
const frontendDir = "./frontend"

// HandleFrontend serves the SPA and static assets (HTML/CSS/JS)
func HandleFrontend(w http.ResponseWriter, r *http.Request) {
	// Serve the main page at root and at /index.html (the service worker
	// precaches both paths, so both must resolve). http.ServeFile would
	// 301-redirect /index.html to ./, so the bytes are written directly.
	if r.URL.Path == "/" || r.URL.Path == "/index.html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data, err := os.ReadFile(filepath.Join(frontendDir, "index.html"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
		return
	}

	if r.URL.Path == "/styles.css" {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "styles.css"))
		return
	}

	if r.URL.Path == "/scripts.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "scripts.js"))
		return
	}

	if r.URL.Path == "/auth.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "auth.js"))
		return
	}

	if r.URL.Path == "/admin.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "admin.js"))
		return
	}

	if r.URL.Path == "/manifest.json" {
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "manifest.json"))
		return
	}

	if r.URL.Path == "/sw.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		http.ServeFile(w, r, filepath.Join(frontendDir, "sw.js"))
		return
	}

	if r.URL.Path == "/icon.svg" {
		w.Header().Set("Content-Type", "image/svg+xml")
		http.ServeFile(w, r, filepath.Join(frontendDir, "icon.svg"))
		return
	}

	if r.URL.Path == "/icon-192.png" || r.URL.Path == "/icon-512.png" {
		w.Header().Set("Content-Type", "image/png")
		http.ServeFile(w, r, filepath.Join(frontendDir, filepath.Base(r.URL.Path)))
		return
	}

	http.NotFound(w, r)
}
