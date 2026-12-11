package backend

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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

	"github.com/go-webauthn/webauthn/protocol"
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
			remembered  INTEGER NOT NULL DEFAULT 0,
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
// WebAuthn user (single admin account)
// ============================================================================

type adminUser struct {
	creds []webauthn.Credential
}

func (u *adminUser) WebAuthnID() []byte                         { return adminUserID }
func (u *adminUser) WebAuthnName() string                       { return "admin" }
func (u *adminUser) WebAuthnDisplayName() string                { return "Dashboard Admin" }
func (u *adminUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func loadAdminUser() (*adminUser, error) {
	rows, err := authDB.Query(`SELECT cred_json FROM auth_credentials ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	user := &adminUser{}
	for rows.Next() {
		var credJSON string
		if err := rows.Scan(&credJSON); err != nil {
			return nil, err
		}
		var cred webauthn.Credential
		if err := json.Unmarshal([]byte(credJSON), &cred); err != nil {
			log.Printf("Warning: skipping unreadable passkey record: %v", err)
			continue
		}
		user.creds = append(user.creds, cred)
	}
	return user, rows.Err()
}

func saveCredential(cred *webauthn.Credential, name string) error {
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	_, err = authDB.Exec(
		`INSERT INTO auth_credentials (cred_id, cred_json, name, created_at) VALUES (?, ?, ?, ?)`,
		hex.EncodeToString(cred.ID), string(credJSON), name, time.Now(),
	)
	return err
}

func updateCredential(cred *webauthn.Credential) {
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return
	}
	authDB.Exec(`UPDATE auth_credentials SET cred_json=? WHERE cred_id=?`,
		string(credJSON), hex.EncodeToString(cred.ID))
}

func deleteCredential(idHex string) error {
	_, err := authDB.Exec(`DELETE FROM auth_credentials WHERE cred_id=?`, idHex)
	return err
}

// ============================================================================
// Helpers
// ============================================================================

func hasPasskeys() bool {
	var n int
	authDB.QueryRow(`SELECT COUNT(*) FROM auth_credentials`).Scan(&n)
	return n > 0
}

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
	name = truncate(strings.TrimSpace(name), 64)
	if name == "" {
		return "Passkey " + time.Now().Format("2006-01-02 15:04")
	}
	return name
}

// ============================================================================
// Enrollment tokens
//
// Single-use tokens that authorize passkey enrollment without any existing
// credential. They are issued only by the CLI (`admin init` / `admin reset`,
// see cli.go) and stored as SHA-256 hashes; the plaintext is printed once.
// ============================================================================

func enrollmentTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// IssueEnrollmentToken mints a fresh single-use enrollment token and returns
// it in plaintext.
func IssueEnrollmentToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	now := time.Now()
	authDB.Exec(`DELETE FROM enrollment_tokens WHERE expires_at < ?`, now)
	_, err := authDB.Exec(
		`INSERT INTO enrollment_tokens (token_hash, expires_at) VALUES (?, ?)`,
		enrollmentTokenHash(token), now.Add(enrollmentTokenTTL),
	)
	return token, err
}

// enrollmentTokenValid reports whether the token exists and has not expired.
// It does not consume the token.
func enrollmentTokenValid(token string) bool {
	var n int
	authDB.QueryRow(`SELECT COUNT(*) FROM enrollment_tokens WHERE token_hash=? AND expires_at>?`,
		enrollmentTokenHash(token), time.Now()).Scan(&n)
	return n > 0
}

// consumeEnrollmentToken deletes the token inside the given transaction and
// reports whether it was valid. Single-use is enforced by the DELETE itself.
func consumeEnrollmentToken(tx *sql.Tx, token string) bool {
	res, err := tx.Exec(`DELETE FROM enrollment_tokens WHERE token_hash=? AND expires_at>?`,
		enrollmentTokenHash(token), time.Now())
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// ============================================================================
// Sessions
// ============================================================================

// devAuthEnabled bypasses passkey/session checks for local testing. It is
// turned on only via the DASHBOARD_DEV_AUTH=1 environment variable (see
// main.go); production deploys never set it, so every request still needs a
// real session.
var devAuthEnabled bool

// EnableDevAuth turns on the local-testing auth bypass.
func EnableDevAuth() { devAuthEnabled = true }

type authSession struct {
	tokenHash  string
	created    time.Time
	lastSeen   time.Time
	expiresAt  time.Time
	remembered bool
	userAgent  string
	ip         string
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func createSession(w http.ResponseWriter, r *http.Request) error {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	token := hex.EncodeToString(buf)
	now := time.Now()
	ttl := sessionAbsTTL

	_, err := authDB.Exec(
		`INSERT INTO auth_sessions (token_hash, created_at, last_seen, expires_at, remembered, user_agent, ip)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		sessionTokenHash(token), now, now, now.Add(ttl), 0,
		truncate(r.UserAgent(), 200), truncate(GetClientIP(r), 100),
	)
	if err != nil {
		return err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl.Seconds()),
	})
	pruneExpiredSessions()
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func sessionFromRequest(r *http.Request) *authSession {
	if devAuthEnabled {
		now := time.Now()
		return &authSession{
			tokenHash: "dev-bypass",
			created:   now,
			lastSeen:  now,
			expiresAt: now.Add(365 * 24 * time.Hour),
			userAgent: "dev-auth-bypass",
			ip:        "127.0.0.1",
		}
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil
	}
	tokenHash := sessionTokenHash(cookie.Value)

	var s authSession
	var remembered int
	err = authDB.QueryRow(
		`SELECT token_hash, created_at, last_seen, expires_at, remembered, user_agent, ip
		 FROM auth_sessions WHERE token_hash=?`, tokenHash,
	).Scan(&s.tokenHash, &s.created, &s.lastSeen, &s.expiresAt, &remembered, &s.userAgent, &s.ip)
	if err != nil {
		return nil
	}
	s.remembered = remembered == 1

	now := time.Now()
	if now.After(s.expiresAt) || now.After(s.lastSeen.Add(sessionIdleTTL)) {
		authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, tokenHash)
		return nil
	}

	authDB.Exec(`UPDATE auth_sessions SET last_seen=? WHERE token_hash=?`, now, tokenHash)
	s.lastSeen = now
	return &s
}

func pruneExpiredSessions() {
	cutoff := time.Now().Add(-sessionRememberTTL)
	authDB.Exec(`DELETE FROM auth_sessions WHERE expires_at < ? OR last_seen < ?`,
		cutoff, time.Now().Add(-sessionIdleTTL))
}

// RequireSession rejects requests without a valid session cookie.
func RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sessionFromRequest(r) == nil {
			writeAuthJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "authentication required",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ============================================================================
// HTTP handlers
// ============================================================================

// HandleAuthLogout destroys the current session and clears the cookie.
func HandleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, sessionTokenHash(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeAuthJSON(w, http.StatusOK, map[string]string{"status": "logged out"})
}

// HandleAuthSession reports whether the caller has a valid session.
func HandleAuthSession(w http.ResponseWriter, r *http.Request) {
	authenticated := sessionFromRequest(r) != nil
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"authenticated": authenticated,
		"hasPasskeys":   hasPasskeys(),
	})
}

// HandleAdminSessions lists active sessions (GET) or revokes one (DELETE).
func HandleAdminSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		listSessions(w, r)
	case http.MethodDelete:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" {
			writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
			return
		}
		authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, req.ID)
		writeAuthJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listSessions(w http.ResponseWriter, r *http.Request) {
	current := sessionFromRequest(r)

	rows, err := authDB.Query(
		`SELECT token_hash, created_at, last_seen, expires_at, remembered, user_agent, ip
		 FROM auth_sessions ORDER BY last_seen DESC`)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()

	type sessionInfo struct {
		ID         string `json:"id"`
		Created    string `json:"created"`
		LastSeen   string `json:"lastSeen"`
		ExpiresAt  string `json:"expiresAt"`
		Remembered bool   `json:"remembered"`
		UserAgent  string `json:"userAgent"`
		IP         string `json:"ip"`
		Current    bool   `json:"current"`
	}
	sessions := []sessionInfo{}
	for rows.Next() {
		var s sessionInfo
		var remembered int
		var created, lastSeen, expiresAt time.Time
		if err := rows.Scan(&s.ID, &created, &lastSeen, &expiresAt, &remembered, &s.UserAgent, &s.IP); err != nil {
			continue
		}
		s.Remembered = remembered == 1
		s.Created = created.Format(time.RFC3339)
		s.LastSeen = lastSeen.Format(time.RFC3339)
		s.ExpiresAt = expiresAt.Format(time.RFC3339)
		s.Current = current != nil && current.tokenHash == s.ID
		sessions = append(sessions, s)
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// HandleAdminPasskeys lists enrolled passkeys (GET) or removes one (DELETE).
func HandleAdminPasskeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		listPasskeys(w)
	case http.MethodDelete:
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" {
			writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
			return
		}
		if err := deleteCredential(req.ID); err != nil {
			writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete failed"})
			return
		}
		writeAuthJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listPasskeys(w http.ResponseWriter) {
	rows, err := authDB.Query(`SELECT cred_id, name, created_at FROM auth_credentials ORDER BY id`)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()

	type passkeyInfo struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		CreatedAt string `json:"createdAt"`
	}
	passkeys := []passkeyInfo{}
	for rows.Next() {
		var p passkeyInfo
		var created time.Time
		if err := rows.Scan(&p.ID, &p.Name, &created); err != nil {
			continue
		}
		p.CreatedAt = created.Format(time.RFC3339)
		passkeys = append(passkeys, p)
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{"passkeys": passkeys})
}

// ============================================================================
// WebAuthn handlers
// ============================================================================

// startRegistration issues WebAuthn registration options for the admin user
// and stores the session under a fresh challenge id.
func startRegistration(w http.ResponseWriter, r *http.Request) {
	user, err := loadAdminUser()
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "user load failed"})
		return
	}
	rpid, origin := rpInfo(r)

	options, session, err := webauthnSvc.BeginRegistration(user,
		webauthn.WithRegistrationRelyingPartyID(rpid),
		webauthn.WithRegistrationOrigin(origin),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		}),
	)
	if err != nil {
		log.Printf("Passkey register begin failed: %v", err)
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "registration failed"})
		return
	}

	respondWithChallenge(w, *session, options)
}

// HandlePasskeyRegisterBegin starts passkey enrollment from an authenticated
// session.
func HandlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	startRegistration(w, r)
}

// HandleEnrollBegin starts passkey enrollment authorized by a one-time
// enrollment token (initial provisioning / post-reset re-enrollment).
func HandleEnrollBegin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !rateLimitLoginAttempts(w, r) {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || !enrollmentTokenValid(req.Token) {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired token"})
		return
	}
	startRegistration(w, r)
}

// finishRegistration is the completion half shared by both enrollment
// handlers: it consumes the challenge, loads the admin user, verifies the
// WebAuthn attestation, and resolves the display name. stage names the flow
// in the failure log. Returns false after writing the error response.
func finishRegistration(w http.ResponseWriter, stage, challengeID string, credential json.RawMessage, name string) (*webauthn.Credential, string, bool) {
	session, ok := consumeChallenge(challengeID)
	if !ok {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "challenge expired or unknown"})
		return nil, "", false
	}

	user, err := loadAdminUser()
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "user load failed"})
		return nil, "", false
	}

	cred, err := webauthnSvc.FinishRegistration(user, session, newFinishRequest(credential))
	if err != nil {
		log.Printf("%s finish failed: %v", stage, err)
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "registration rejected"})
		return nil, "", false
	}

	return cred, credentialDisplayName(name), true
}

// HandleEnrollFinish completes token-authorized enrollment. The token is
// consumed atomically together with the credential insert, and a session
// cookie is set so the admin is signed in right away.
func HandleEnrollFinish(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !rateLimitLoginAttempts(w, r) {
		return
	}
	var req struct {
		Token       string          `json:"token"`
		ChallengeID string          `json:"challengeId"`
		Credential  json.RawMessage `json:"credential"`
		Name        string          `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil || !enrollmentTokenValid(req.Token) {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired token"})
		return
	}

	cred, name, ok := finishRegistration(w, "Enrollment", req.ChallengeID, req.Credential, req.Name)
	if !ok {
		return
	}

	// Consume the token and store the credential in one transaction so a
	// single token yields exactly one passkey.
	tx, err := authDB.Begin()
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if !consumeEnrollmentToken(tx, req.Token) {
		tx.Rollback()
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "token already used"})
		return
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		tx.Rollback()
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if _, err := tx.Exec(
		`INSERT INTO auth_credentials (cred_id, cred_json, name, created_at) VALUES (?, ?, ?, ?)`,
		hex.EncodeToString(cred.ID), string(credJSON), name, time.Now(),
	); err != nil {
		tx.Rollback()
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "save failed"})
		return
	}
	if err := tx.Commit(); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	log.Printf("Passkey enrolled via token: %s from %s", name, GetClientIP(r))
	if err := createSession(w, r); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{"status": "enrolled", "name": name})
}

// HandlePasskeyRegisterFinish completes passkey enrollment (session required).
func HandlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var req struct {
		ChallengeID string          `json:"challengeId"`
		Credential  json.RawMessage `json:"credential"`
		Name        string          `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	cred, name, ok := finishRegistration(w, "Passkey register", req.ChallengeID, req.Credential, req.Name)
	if !ok {
		return
	}
	if err := saveCredential(cred, name); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "save failed"})
		return
	}
	log.Printf("Passkey enrolled: %s from %s", name, GetClientIP(r))
	writeAuthJSON(w, http.StatusOK, map[string]any{"status": "enrolled", "name": name})
}

// HandlePasskeyLoginBegin starts a passkey login (discoverable).
func HandlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !rateLimitLoginAttempts(w, r) {
		return
	}

	rpid, origin := rpInfo(r)
	options, session, err := webauthnSvc.BeginDiscoverableLogin(
		webauthn.WithLoginRelyingPartyID(rpid),
		webauthn.WithLoginOrigin(origin),
		webauthn.WithUserVerification(protocol.VerificationRequired),
	)
	if err != nil {
		log.Printf("Passkey login begin failed: %v", err)
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}

	respondWithChallenge(w, *session, options)
}

// HandlePasskeyLoginFinish verifies an assertion and sets a session cookie.
func HandlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !rateLimitLoginAttempts(w, r) {
		return
	}

	var req struct {
		ChallengeID string          `json:"challengeId"`
		Credential  json.RawMessage `json:"credential"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	session, ok := consumeChallenge(req.ChallengeID)
	if !ok {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "challenge expired or unknown"})
		return
	}

	lookup := func(rawID, userHandle []byte) (webauthn.User, error) {
		user, err := loadAdminUser()
		if err != nil {
			return nil, err
		}
		idHex := hex.EncodeToString(rawID)
		for _, c := range user.creds {
			if hex.EncodeToString(c.ID) == idHex {
				return user, nil
			}
		}
		return nil, fmt.Errorf("unknown credential")
	}

	_, cred, err := webauthnSvc.FinishPasskeyLogin(lookup, session, newFinishRequest(req.Credential))
	if err != nil {
		log.Printf("WARNING: failed passkey login from %s: %v", GetClientIP(r), err)
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "passkey rejected"})
		return
	}
	updateCredential(cred) // persist updated signature counter

	if err := createSession(w, r); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{"status": "authenticated"})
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
