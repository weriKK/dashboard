package main

import (
	"context"
	"dashboard/backend"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func main() {
	backend.AppVersion = os.Getenv("DASHBOARD_VERSION")

	// Load configuration
	if err := backend.LoadConfig(); err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	// Auth store path (next to the ML database).
	dbPath := backend.Cfg.ML.DBPath
	if dbPath == "" {
		dbPath = "data/ml_preferences.db"
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}
	authPath := filepath.Join(filepath.Dir(dbPath), "auth.db")

	// CLI mode: `dashboard-backend admin init|reset` operates on the auth
	// store and exits without starting the server. Works via docker exec.
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		os.Exit(backend.RunAdminCLI(authPath, os.Args[2:]))
	}

	// Initialize caches
	backend.InitFeedCache()

	// Initialize SQLite store for ML persistence
	if err := backend.OpenStore(dbPath); err != nil {
		log.Fatalf("Failed to open store: %v", err)
	}
	defer backend.CloseStore()

	// Initialize session/passkey auth store (next to the ML database)
	if err := backend.InitAuth(authPath); err != nil {
		log.Fatalf("Failed to open auth store: %v", err)
	}
	defer backend.CloseAuth()

	if err := backend.PruneOldEvents(backend.Cfg.ML.RetentionDays); err != nil {
		log.Printf("Warning: failed to prune old events: %v", err)
	}
	if err := backend.LoadTokenWeights(); err != nil {
		log.Fatalf("Failed to load token weights: %v", err)
	}
	if err := backend.ApplyTokenDecay(); err != nil {
		log.Printf("Warning: failed to apply token decay: %v", err)
	}

	// Start background workers
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go backend.RefreshFeedsWorker(ctx)

	// Hourly token-weight decay so stale interests fade in long-running
	// servers without needing a restart or a manual admin click.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := backend.ApplyTokenDecay(); err != nil {
					log.Printf("Warning: hourly token decay failed: %v", err)
				}
			}
		}
	}()

	// Initial feed fetch
	for _, category := range backend.Cfg.Feeds {
		for _, source := range category.Sources {
			if source.Disabled {
				continue
			}
			go func(cat string, src backend.FeedSource) {
				backend.FeedCacheMu.Lock()
				_, err := backend.FetchFeed(context.Background(), src, cat)
				if err != nil {
					log.Printf("Error fetching %s: %v", src.Name, err)
				}
				backend.FeedCacheMu.Unlock()
			}(category.Category, source)
		}
	}

	// Setup HTTP routes
	mux := http.NewServeMux()

	// API endpoints with rate limiting
	// Read endpoints: 300 requests/minute per IP
	// Write endpoints: 120 requests/minute per IP

	mux.Handle("/api/dashboard", backend.RateLimitMiddleware(http.HandlerFunc(backend.HandleDashboard), 300))

	// Click feedback: session-authenticated only. Unsigned reports are
	// silently dropped (with a warning log) by FeedbackGate.
	feedbackHandler := backend.FeedbackGate(
		backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleClickFeedback), 1024*10),
	)
	feedbackHandler = backend.RateLimitMiddleware(feedbackHandler, 10)
	mux.Handle("/api/feedback", feedbackHandler)

	// Authentication endpoints.
	// Passkey-login and token-based enrollment are rate-limited per /8 CIDR
	// inside the handlers.
	mux.Handle("/api/auth/logout", backend.RequireSession(http.HandlerFunc(backend.HandleAuthLogout)))
	mux.Handle("/api/auth/enroll/begin", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleEnrollBegin), 4096))
	mux.Handle("/api/auth/enroll/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleEnrollFinish), 64*1024))
	mux.Handle("/api/auth/session", http.HandlerFunc(backend.HandleAuthSession))
	mux.Handle("/api/auth/passkey/login/begin", http.HandlerFunc(backend.HandlePasskeyLoginBegin))
	mux.Handle("/api/auth/passkey/login/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandlePasskeyLoginFinish), 64*1024))
	mux.Handle("/api/auth/passkey/register/begin", backend.RequireSession(http.HandlerFunc(backend.HandlePasskeyRegisterBegin)))
	mux.Handle("/api/auth/passkey/register/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandlePasskeyRegisterFinish), 64*1024))
	mux.Handle("/api/auth/passkeys", backend.RequireSession(http.HandlerFunc(backend.HandleAdminPasskeys)))
	mux.Handle("/api/auth/sessions", backend.RequireSession(http.HandlerFunc(backend.HandleAdminSessions)))

	// Admin API: behind-the-scenes console endpoints, session-gated.
	adminWrap := func(h http.Handler) http.Handler {
		return backend.RequireSession(backend.RateLimitMiddleware(backend.MaxBodySizeMiddleware(h, 1024), 120))
	}
	mux.Handle("/api/admin/status", adminWrap(http.HandlerFunc(backend.HandleAdminStatus)))
	mux.Handle("/api/admin/refresh", adminWrap(http.HandlerFunc(backend.HandleAdminRefresh)))
	mux.Handle("/api/admin/ml/reset", adminWrap(http.HandlerFunc(backend.HandleAdminMLReset)))
	mux.Handle("/api/admin/ml/prune", adminWrap(http.HandlerFunc(backend.HandleAdminMLPrune)))
	mux.Handle("/api/admin/ml/decay", adminWrap(http.HandlerFunc(backend.HandleAdminMLDecay)))
	mux.Handle("/api/admin/feeds/save", adminWrap(http.HandlerFunc(backend.HandleAdminFeedSave)))
	mux.Handle("/api/admin/feeds/delete", adminWrap(http.HandlerFunc(backend.HandleAdminFeedDelete)))
	mux.Handle("/api/admin/feeds/toggle", adminWrap(http.HandlerFunc(backend.HandleAdminFeedToggle)))

	// Serve frontend
	mux.HandleFunc("/", backend.HandleFrontend)
	// Apply CORS middleware
	handler := backend.CORSMiddleware(mux)

	// Start server
	addr := fmt.Sprintf(":%d", backend.Cfg.Server.Port)
	log.Printf("Starting server on %s", addr)
	if err := http.ListenAndServe(addr, handler); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}
