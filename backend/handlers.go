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
	w.Header().Set("Cache-Control", "no-cache")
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
		MetricsClick(false)
		http.Error(w, "Failed to persist click feedback", http.StatusInternalServerError)
		return
	}
	MetricsClick(true)

	log.Printf("Recorded click feedback: %s", feedback.ItemTitle)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
}

// frontendDir is the directory served for the SPA shell and static assets.
const frontendDir = "./frontend"

// staticAssets maps frontend asset paths to their content types, served
// from frontendDir. Paths come from this table only, so the file names
// handed to http.ServeFile are never user-controlled.
var staticAssets = map[string]string{
	"/styles.css": "text/css; charset=utf-8",
	"/scripts.js": "application/javascript; charset=utf-8",
	"/auth.js":    "application/javascript; charset=utf-8",
	"/admin.js":   "application/javascript; charset=utf-8",
}

// HandleFrontend serves the SPA and static assets (HTML/CSS/JS)
func HandleFrontend(w http.ResponseWriter, r *http.Request) {
	// Serve the main page at root and at /index.html directly, so neither
	// path redirects. http.ServeFile would 301-redirect /index.html to ./,
	// so the bytes are written directly.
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

	if contentType, ok := staticAssets[r.URL.Path]; ok {
		w.Header().Set("Content-Type", contentType)
		http.ServeFile(w, r, filepath.Join(frontendDir, r.URL.Path[1:]))
		return
	}

	http.NotFound(w, r)
}

// ============================================================================
// Click feedback gate
// ============================================================================

// FeedbackGate allows click reports only from authenticated sessions.
// Unsigned reports are silently accepted (200) but not persisted, with a
// warning log so probing is visible.
func FeedbackGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sessionFromRequest(r) == nil {
			log.Printf("WARNING: unsigned click report ignored from %s", GetClientIP(r))
			MetricsClick(false)
			writeAuthJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
