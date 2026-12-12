package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// initTempAuth opens a fresh auth store in t.TempDir(), independent of the
// developer's real auth.db, and restores the previous globals afterwards.
// Cfg must already be set (InitAuth reads Cfg.Server.RPOrigins) — the
// default config yields RPOrigins ["http://localhost:8080"], which matches
// httptest requests with Host "localhost:8080".
func initTempAuth(t *testing.T) {
	t.Helper()
	oldDB := authDB
	if err := InitAuth(filepath.Join(t.TempDir(), "auth_test.db")); err != nil {
		t.Fatalf("InitAuth: %v", err)
	}
	t.Cleanup(func() {
		CloseAuth()
		authDB = oldDB
		chalMu.Lock()
		webauthnChals = map[string]challengeEntry{}
		chalMu.Unlock()
	})
}

// newSessionCookie creates a real session in the auth store and returns the
// cookie a browser would send back.
func newSessionCookie(t *testing.T) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := createSession(rec, httptest.NewRequest(http.MethodPost, "/", nil)); err != nil {
		t.Fatalf("createSession: %v", err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatal("createSession did not set a session cookie")
	return nil
}

func authRequest(method, path, body string, cookie *http.Cookie) *http.Request {
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = "localhost:8080"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestHandleAuthSessionUnauthenticated(t *testing.T) {
	initTempAuth(t)
	rec := httptest.NewRecorder()
	HandleAuthSession(rec, authRequest(http.MethodGet, "/api/auth/session", "", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["authenticated"] != false {
		t.Errorf("authenticated = %v, want false", body["authenticated"])
	}
	if body["hasPasskeys"] != false {
		t.Errorf("hasPasskeys = %v, want false", body["hasPasskeys"])
	}
}

func TestRequireSessionGatesAdminRoutes(t *testing.T) {
	initTempAuth(t)
	resetRateLimiter(t)
	handler := RequireSession(http.HandlerFunc(HandleAdminPasskeys))

	// No cookie: 401 with a JSON error.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authRequest(http.MethodGet, "/api/auth/passkeys", "", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["error"] != "authentication required" {
		t.Errorf("error = %q, want %q", body["error"], "authentication required")
	}

	// Forged cookie: also 401.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, authRequest(http.MethodGet, "/api/auth/passkeys", "", &http.Cookie{
		Name: sessionCookieName, Value: "not-a-real-session-token",
	}))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("forged cookie status = %d, want 401", rec.Code)
	}

	// Real session: 200 with an empty passkey list.
	cookie := newSessionCookie(t)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, authRequest(http.MethodGet, "/api/auth/passkeys", "", cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d, want 200", rec.Code)
	}
	var list map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if passkeys, ok := list["passkeys"].([]any); !ok || len(passkeys) != 0 {
		t.Errorf("passkeys = %v, want empty list", list["passkeys"])
	}
}

func TestHandleAuthLogout(t *testing.T) {
	initTempAuth(t)
	cookie := newSessionCookie(t)

	// Sanity: session is valid before logout.
	if sessionFromRequest(authRequest(http.MethodGet, "/", "", cookie)) == nil {
		t.Fatal("session should be valid before logout")
	}

	rec := httptest.NewRecorder()
	HandleAuthLogout(rec, authRequest(http.MethodPost, "/api/auth/logout", "", cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	// Cookie cleared with a negative Max-Age.
	var cleared *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			cleared = c
		}
	}
	if cleared == nil {
		t.Fatal("logout did not clear the session cookie")
	}
	if cleared.MaxAge >= 0 {
		t.Errorf("cleared cookie MaxAge = %d, want negative", cleared.MaxAge)
	}

	// The session no longer resolves.
	if sessionFromRequest(authRequest(http.MethodGet, "/", "", cookie)) != nil {
		t.Error("session should be invalid after logout")
	}
}

func TestLoginRateLimitPerCidr(t *testing.T) {
	initTempAuth(t)
	resetRateLimiter(t)

	// 3 attempts per minute per /8 CIDR, then 429.
	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		HandlePasskeyLoginBegin(rec, authRequest(http.MethodPost, "/api/auth/passkey/login/begin", "", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: status = %d, want 200", i+1, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	HandlePasskeyLoginBegin(rec, authRequest(http.MethodPost, "/api/auth/passkey/login/begin", "", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("4th attempt status = %d, want 429", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["error"] != "too many attempts" {
		t.Errorf("error = %q, want %q", body["error"], "too many attempts")
	}
}

func TestEnrollBeginTokenFlow(t *testing.T) {
	initTempAuth(t)
	resetRateLimiter(t)

	token, err := IssueEnrollmentToken()
	if err != nil {
		t.Fatalf("IssueEnrollmentToken: %v", err)
	}

	// Bad token: 401.
	rec := httptest.NewRecorder()
	HandleEnrollBegin(rec, authRequest(http.MethodPost, "/api/auth/enroll/begin", `{"token":"deadbeef"}`, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", rec.Code)
	}

	// Good token: begin returns a challenge id and WebAuthn public key
	// options. Begin does not consume the token (consumption happens in
	// finish, atomically with the credential insert), so the full finish
	// flow is not exercised here — it requires a real WebAuthn
	// attestation from an authenticator.
	rec = httptest.NewRecorder()
	HandleEnrollBegin(rec, authRequest(http.MethodPost, "/api/auth/enroll/begin",
		`{"token":"`+token+`"}`, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("good token status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	challengeID, ok := body["challengeId"].(string)
	if !ok || challengeID == "" {
		t.Errorf("challengeId = %v, want non-empty string", body["challengeId"])
	}
	if body["publicKey"] == nil {
		t.Error("publicKey missing from begin response")
	}

	// The challenge is consumable exactly once.
	if _, ok := consumeChallenge(challengeID); !ok {
		t.Error("challenge should be consumable after begin")
	}
	if _, ok := consumeChallenge(challengeID); ok {
		t.Error("challenge should not be consumable twice")
	}

	// Token still valid after begin (begin must not consume it).
	if !enrollmentTokenValid(token) {
		t.Error("enrollment token should still be valid after begin")
	}
}

func TestEnrollmentTokenIssueAndConsume(t *testing.T) {
	initTempAuth(t)

	token, err := IssueEnrollmentToken()
	if err != nil {
		t.Fatalf("IssueEnrollmentToken: %v", err)
	}
	if len(token) != 64 {
		t.Errorf("token length = %d, want 64 hex chars", len(token))
	}
	if !enrollmentTokenValid(token) {
		t.Error("fresh token should be valid")
	}

	// Consume inside a transaction: first consume succeeds, second fails.
	tx, err := authDB.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer tx.Rollback()
	if !consumeEnrollmentToken(tx, token) {
		t.Error("first consume should succeed")
	}
	if consumeEnrollmentToken(tx, token) {
		t.Error("second consume of the same token should fail")
	}
	tx.Commit()

	if enrollmentTokenValid(token) {
		t.Error("consumed token should no longer be valid")
	}
}

func TestRunAdminCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "auth_cli.db")

	// Usage error: exit code 2.
	code := RunAdminCLI(dbPath, []string{"bogus"})
	if code != 2 {
		t.Errorf("bogus command exit code = %d, want 2", code)
	}

	// First init: exit 0, prints a single-use enrollment token.
	var token string
	out := captureStdout(t, func() {
		if c := RunAdminCLI(dbPath, []string{"init"}); c != 0 {
			t.Errorf("first init exit code = %d, want 0", c)
		}
	})
	lines := strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' })
	var last string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			last = strings.TrimSpace(l)
		}
	}
	if len(last) != 64 {
		t.Errorf("stdout token = %q, want 64 hex chars", last)
	}
	token = last

	// admin init refuses (exit 1) only when passkeys are already enrolled,
	// so enroll a dummy credential first.
	if err := InitAuth(dbPath); err != nil {
		t.Fatalf("InitAuth to seed credential: %v", err)
	}
	if _, err := authDB.Exec(`INSERT INTO auth_credentials (cred_id, cred_json, name, created_at)
		VALUES ('deadbeef', '{}', 'seeded', '2024-01-01 00:00:00')`); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	CloseAuth()

	captureStdout(t, func() {
		if c := RunAdminCLI(dbPath, []string{"init"}); c != 1 {
			t.Errorf("init with enrolled passkey exit code = %d, want 1", c)
		}
	})

	// The minted token is valid in the store (re-open after CLI closed it).
	if err := InitAuth(dbPath); err != nil {
		t.Fatalf("InitAuth after CLI: %v", err)
	}
	if !enrollmentTokenValid(token) {
		t.Error("token from first init should be valid")
	}
	CloseAuth()

	// Reset: exit 0, invalidates the old token and issues a fresh one.
	var newToken string
	out = captureStdout(t, func() {
		if c := RunAdminCLI(dbPath, []string{"reset"}); c != 0 {
			t.Errorf("reset exit code = %d, want 0", c)
		}
	})
	lines = strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' })
	last = ""
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			last = strings.TrimSpace(l)
		}
	}
	newToken = last
	if len(newToken) != 64 || newToken == token {
		t.Errorf("reset token = %q, want a fresh 64-char token", newToken)
	}

	if err := InitAuth(dbPath); err != nil {
		t.Fatalf("InitAuth after reset: %v", err)
	}
	if enrollmentTokenValid(token) {
		t.Error("old token should be invalidated by reset")
	}
	if !enrollmentTokenValid(newToken) {
		t.Error("fresh token from reset should be valid")
	}
	CloseAuth()
}

func TestDevAuthBypass(t *testing.T) {
	tmpDir := t.TempDir()
	if err := InitAuth(filepath.Join(tmpDir, "auth_dev.db")); err != nil {
		t.Fatalf("InitAuth: %v", err)
	}
	defer CloseAuth()

	// Without the bypass, an unauthenticated request is rejected.
	rec := httptest.NewRecorder()
	RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d", rec.Code)
	}

	// With the bypass on, the same request passes and the session endpoint
	// reports authenticated.
	EnableDevAuth()
	defer func() { devAuthEnabled = false }()

	rec = httptest.NewRecorder()
	RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with dev auth, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	HandleAuthSession(rec, httptest.NewRequest(http.MethodGet, "/api/auth/session", nil))
	var sess struct {
		Authenticated bool `json:"authenticated"`
	}
	json.Unmarshal(rec.Body.Bytes(), &sess)
	if !sess.Authenticated {
		t.Fatal("expected authenticated=true with dev auth")
	}
}

// B18 regression lock: pruneExpiredSessions must delete sessions past the
// absolute remember-TTL expiry or idle beyond sessionIdleTTL, keep fresh
// sessions, and leave recently-expired-but-recently-seen sessions to the
// lazy per-request cleanup in sessionFromRequest.
func TestPruneExpiredSessions(t *testing.T) {
	initTempAuth(t)

	now := time.Now()
	insert := func(hash string, created, lastSeen, expiresAt time.Time) {
		t.Helper()
		if _, err := authDB.Exec(
			`INSERT INTO auth_sessions (token_hash, created_at, last_seen, expires_at, user_agent, ip)
			 VALUES (?, ?, ?, ?, '', '')`,
			hash, created, lastSeen, expiresAt); err != nil {
			t.Fatalf("insert session %s: %v", hash, err)
		}
	}
	insert("fresh", now, now, now.Add(sessionAbsTTL))
	// "expired" is past the absolute remember-TTL cutoff (30d), so the bulk
	// sweep must delete it even though it was seen recently.
	insert("expired", now.Add(-2*sessionAbsTTL), now, now.Add(-31*24*time.Hour))
	insert("idle", now.Add(-2*sessionIdleTTL), now.Add(-13*time.Hour), now.Add(sessionAbsTTL))
	insert("recently-expired", now.Add(-2*sessionAbsTTL), now, now.Add(-time.Hour))

	pruneExpiredSessions()

	rows, err := authDB.Query(`SELECT token_hash FROM auth_sessions`)
	if err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	defer rows.Close()
	var survivors []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			t.Fatalf("scan: %v", err)
		}
		survivors = append(survivors, hash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}

	// "expired" (past the 30d cutoff) and "idle" are swept; "fresh" survives.
	// "recently-expired" also survives the bulk sweep because its expires_at
	// is newer than the remember-TTL cutoff — it is removed lazily on the
	// next request.
	if len(survivors) != 2 {
		t.Fatalf("survivors = %v, want [fresh recently-expired]", survivors)
	}
	seen := map[string]bool{}
	for _, h := range survivors {
		seen[h] = true
	}
	if !seen["fresh"] || !seen["recently-expired"] {
		t.Errorf("survivors = %v, want fresh and recently-expired", survivors)
	}
}
