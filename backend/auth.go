package backend

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/webauthn"
	_ "modernc.org/sqlite"
)

// ============================================================================
// Session & passkey authentication (passkey-only).
//
//   - WebAuthn passkeys are the only way to log in; a successful assertion
//     sets an HttpOnly session cookie
//   - The first passkey is provisioned with a one-time enrollment token from
//     the CLI (`dashboard-backend admin init` / `admin reset`, see cli.go);
//     further passkeys can be enrolled from an authenticated session
//   - /api/admin/* and /api/feedback require a valid session
//
// Session policy: 12h idle, 7d absolute. Login attempts are rate-limited
// to 3/min per /8 IPv4 CIDR.
// ============================================================================

const (
	sessionCookieName  = "dashboard_session"
	sessionIdleTTL     = 12 * time.Hour
	sessionAbsTTL      = 7 * 24 * time.Hour
	sessionRememberTTL = 30 * 24 * time.Hour
	challengeTTL       = 5 * time.Minute

	// enrollmentTokenTTL is how long a CLI-issued enrollment token stays valid.
	enrollmentTokenTTL = 5 * time.Minute

	// Truncation limits for stored session metadata and passkey names.
	maxUserAgentLen      = 200
	maxClientIPLen       = 100
	maxCredentialNameLen = 64
)

var (
	authDB        *sql.DB
	webauthnSvc   *webauthn.WebAuthn
	adminUserID   []byte
	chalMu        sync.Mutex
	webauthnChals = map[string]challengeEntry{}
)

type challengeEntry struct {
	session   webauthn.SessionData
	createdAt time.Time
}

// InitAuth opens the auth database and prepares the WebAuthn service.
func InitAuth(dbPath string) error {
	var err error
	authDB, err = sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("failed to open auth database: %w", err)
	}
	if _, err := authDB.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return fmt.Errorf("failed to set WAL mode: %w", err)
	}

	schema := `
		CREATE TABLE IF NOT EXISTS auth_sessions (
			token_hash TEXT PRIMARY KEY,
			created_at  DATETIME NOT NULL,
			last_seen   DATETIME NOT NULL,
			expires_at  DATETIME NOT NULL,
			user_agent  TEXT NOT NULL DEFAULT '',
			ip          TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS auth_credentials (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			cred_id    TEXT NOT NULL UNIQUE,
			cred_json  TEXT NOT NULL,
			name       TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL
		);
		CREATE TABLE IF NOT EXISTS auth_meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS enrollment_tokens (
			token_hash TEXT PRIMARY KEY,
			expires_at DATETIME NOT NULL
		);
	`
	if _, err := authDB.Exec(schema); err != nil {
		return fmt.Errorf("failed to create auth tables: %w", err)
	}

	// Stable user handle for the single admin account.
	var hexID string
	if err := authDB.QueryRow(`SELECT value FROM auth_meta WHERE key='admin_user_id'`).Scan(&hexID); err == nil {
		adminUserID, err = hex.DecodeString(hexID)
		if err != nil {
			return fmt.Errorf("corrupt admin user id: %w", err)
		}
	} else if err == sql.ErrNoRows {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		adminUserID = buf
		if _, err := authDB.Exec(`INSERT INTO auth_meta (key, value) VALUES ('admin_user_id', ?)`, hex.EncodeToString(buf)); err != nil {
			return err
		}
	} else {
		return err
	}

	// Base config; per-request RPID/origin options override the RP ID, but the
	// origin is validated against RPOrigins, so every origin the dashboard is
	// served from must be listed in server.rpOrigins (config.yaml).
	allowedOrigins := Cfg.Server.RPOrigins
	if len(allowedOrigins) == 0 {
		allowedOrigins = []string{"http://localhost:8080"}
	}
	webauthnSvc, err = webauthn.New(&webauthn.Config{
		RPDisplayName: "Personal Dashboard",
		RPID:          "localhost",
		RPOrigins:     allowedOrigins,
	})
	if err != nil {
		return fmt.Errorf("failed to initialize webauthn: %w", err)
	}

	pruneExpiredSessions()
	log.Println("Auth store initialized:", dbPath)
	return nil
}

func CloseAuth() {
	if authDB != nil {
		authDB.Close()
	}
}

// ============================================================================
// Helpers
// ============================================================================

// isHTTPS reports whether the request arrived over TLS (directly or via proxy).
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// rpInfo derives the WebAuthn relying party ID and origin for a request.
// The derived origin must be listed in server.rpOrigins or the ceremony
// will be rejected by go-webauthn's RPOrigins validation.
func rpInfo(r *http.Request) (rpid string, origin string) {
	host := r.Host
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return hostname, scheme + "://" + host
}

// cidrKey groups clients by /8 IPv4 block for login rate limiting.
func cidrKey(clientIP string) string {
	// X-Forwarded-For may be a list; take the first entry.
	if i := strings.Index(clientIP, ","); i >= 0 {
		clientIP = strings.TrimSpace(clientIP[:i])
	}
	if i := strings.LastIndex(clientIP, ":"); i >= 0 && !strings.Contains(clientIP, ".") {
		clientIP = clientIP[:i] // strip IPv6 port if present
	}
	ip := net.ParseIP(clientIP)
	if ip == nil {
		return "unknown"
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.0.0.0/8", v4[0])
	}
	return ip.String()
}

func consumeChallenge(id string) (webauthn.SessionData, bool) {
	chalMu.Lock()
	defer chalMu.Unlock()
	e, ok := webauthnChals[id]
	delete(webauthnChals, id)
	if !ok || time.Since(e.createdAt) > challengeTTL {
		return webauthn.SessionData{}, false
	}
	return e.session, true
}

func writeAuthJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// rateLimitLoginAttempts enforces the 3/min-per-/8-CIDR limit shared by all
// enrollment and login endpoints. It writes the 429 response and returns
// false when the caller is over the limit.
func rateLimitLoginAttempts(w http.ResponseWriter, r *http.Request) bool {
	if !rateLimiter.IsAllowedInWindow("login:"+cidrKey(GetClientIP(r)), 3, time.Minute) {
		writeAuthJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts"})
		return false
	}
	return true
}

// respondWithChallenge stores a WebAuthn session under a fresh random
// challenge id and returns the begin-ceremony response payload.
func respondWithChallenge(w http.ResponseWriter, session webauthn.SessionData, options any) {
	chalMu.Lock()
	buf := make([]byte, 16)
	rand.Read(buf)
	challengeID := hex.EncodeToString(buf)
	webauthnChals[challengeID] = challengeEntry{session: session, createdAt: time.Now()}
	chalMu.Unlock()

	writeAuthJSON(w, http.StatusOK, map[string]any{
		"challengeId": challengeID,
		"publicKey":   options,
	})
}

// newFinishRequest builds the synthetic POST request go-webauthn needs to
// read the attestation/assertion body.
func newFinishRequest(credential json.RawMessage) *http.Request {
	return &http.Request{
		Method: http.MethodPost,
		Body:   io.NopCloser(bytes.NewReader(credential)),
	}
}

// credentialDisplayName resolves the stored passkey name: trimmed, capped at
// 64 bytes, with a timestamped default when empty.
func credentialDisplayName(name string) string {
	name = truncate(strings.TrimSpace(name), maxCredentialNameLen)
	if name == "" {
		return "Passkey " + time.Now().Format("2006-01-02 15:04")
	}
	return name
}

// truncate caps s at n bytes without splitting a UTF-8 rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
