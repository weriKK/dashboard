package main

import (
	"context"
	"dashboard/backend"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const (
	// Server timeouts: readHeaderTimeout guards slow-header attacks; the
	// write and idle timeouts bound response writes and keep-alive waits.
	readHeaderTimeout = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 120 * time.Second
	// shutdownTimeout bounds the graceful-shutdown drain.
	shutdownTimeout = 10 * time.Second

	// Body-size caps per endpoint class.
	enrollBeginMaxBody = 4096
	adminMaxBody       = 1024
	authMaxBody        = 64 * 1024
	feedbackMaxBody    = 1024 * 10

	// Per-IP request budgets, in requests per minute.
	dashboardRateLimit = 300
	adminRateLimit     = 120
	feedbackRateLimit  = 10
)

func main() {
	backend.AppVersion = os.Getenv("DASHBOARD_VERSION")

	// Local-testing auth bypass: skips passkey/session checks entirely.
	// Never set this in production deploys.
	if os.Getenv("DASHBOARD_DEV_AUTH") == "1" {
		backend.EnableDevAuth()
		log.Printf("WARNING: DASHBOARD_DEV_AUTH=1 — auth bypassed for local testing")
	}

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

	// Signal context: canceled on SIGINT/SIGTERM so background workers stop.
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	// Background feed fetches derive from the shutdown-aware context too, so
	// an in-flight fetch is aborted rather than outliving shutdown.
	backend.SetAppContext(sigCtx)

	// Start background workers
	ctx, cancel := context.WithCancel(sigCtx)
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
			backend.FetchFeedAsync(category.Category, source, fmt.Sprintf("Error fetching %s", source.Name))
		}
	}

	// Setup HTTP routes
	mux := http.NewServeMux()

	// API endpoints with rate limiting
	// Read endpoints: 300 requests/minute per IP
	// Write endpoints: 120 requests/minute per IP

	// Liveness probe: no auth, no rate limit.
	mux.HandleFunc("/api/healthz", backend.HandleHealthz)

	mux.Handle("/api/dashboard", backend.RateLimitMiddleware(http.HandlerFunc(backend.HandleDashboard), dashboardRateLimit))

	// Click feedback: session-authenticated only. Unsigned reports are
	// silently dropped (with a warning log) by FeedbackGate.
	feedbackHandler := backend.FeedbackGate(
		backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleClickFeedback), feedbackMaxBody),
	)
	feedbackHandler = backend.RateLimitMiddleware(feedbackHandler, feedbackRateLimit)
	mux.Handle("/api/feedback", feedbackHandler)

	// Authentication endpoints.
	// Passkey-login and token-based enrollment are rate-limited per /8 CIDR
	// inside the handlers.
	mux.Handle("/api/auth/logout", backend.RequireSession(http.HandlerFunc(backend.HandleAuthLogout)))
	mux.Handle("/api/auth/enroll/begin", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleEnrollBegin), enrollBeginMaxBody))
	mux.Handle("/api/auth/enroll/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandleEnrollFinish), authMaxBody))
	mux.Handle("/api/auth/session", http.HandlerFunc(backend.HandleAuthSession))
	mux.Handle("/api/auth/passkey/login/begin", http.HandlerFunc(backend.HandlePasskeyLoginBegin))
	mux.Handle("/api/auth/passkey/login/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandlePasskeyLoginFinish), authMaxBody))
	mux.Handle("/api/auth/passkey/register/begin", backend.RequireSession(http.HandlerFunc(backend.HandlePasskeyRegisterBegin)))
	mux.Handle("/api/auth/passkey/register/finish", backend.MaxBodySizeMiddleware(http.HandlerFunc(backend.HandlePasskeyRegisterFinish), authMaxBody))
	mux.Handle("/api/auth/passkeys", backend.RequireSession(http.HandlerFunc(backend.HandleAdminPasskeys)))
	mux.Handle("/api/auth/sessions", backend.RequireSession(http.HandlerFunc(backend.HandleAdminSessions)))

	// Admin API: behind-the-scenes console endpoints, session-gated.
	adminWrap := func(h http.Handler) http.Handler {
		return backend.RequireSession(backend.RateLimitMiddleware(backend.MaxBodySizeMiddleware(h, adminMaxBody), adminRateLimit))
	}
	mux.Handle("/api/admin/status", adminWrap(http.HandlerFunc(backend.HandleAdminStatus)))
	mux.Handle("/api/admin/refresh", adminWrap(http.HandlerFunc(backend.HandleAdminRefresh)))
	mux.Handle("/api/admin/ml/reset", adminWrap(http.HandlerFunc(backend.HandleAdminMLReset)))
	mux.Handle("/api/admin/ml/prune", adminWrap(http.HandlerFunc(backend.HandleAdminMLPrune)))
	mux.Handle("/api/admin/ml/decay", adminWrap(http.HandlerFunc(backend.HandleAdminMLDecay)))
	mux.Handle("/api/admin/feeds/save", adminWrap(http.HandlerFunc(backend.HandleAdminFeedSave)))
	mux.Handle("/api/admin/feeds/delete", adminWrap(http.HandlerFunc(backend.HandleAdminFeedDelete)))
	mux.Handle("/api/admin/feeds/toggle", adminWrap(http.HandlerFunc(backend.HandleAdminFeedToggle)))
	mux.Handle("/api/admin/metrics", adminWrap(http.HandlerFunc(backend.HandleMetrics)))

	// Serve frontend
	mux.HandleFunc("/", backend.HandleFrontend)

	// Start server with graceful shutdown on SIGINT/SIGTERM.
	addr := fmt.Sprintf(":%d", backend.Cfg.Server.Port)
	log.Printf("Starting server on %s", addr)
	srv := &http.Server{
		Addr: addr,
		// Observability wraps the security-headers-wrapped mux so every
		// response (API, frontend, 404s, errors) is logged and counted.
		Handler:           backend.ObserveMiddleware(backend.SecurityHeadersMiddleware(mux)),
		ReadHeaderTimeout: readHeaderTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}

	srvErr := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErr <- err
		}
	}()

	select {
	case err := <-srvErr:
		log.Fatalf("Server error: %v", err)
	case <-sigCtx.Done():
		log.Printf("Shutting down...")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer shutdownCancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("Shutdown error: %v", err)
		}
	}
}
