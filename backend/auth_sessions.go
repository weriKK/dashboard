package backend

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"time"
)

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
	tokenHash string
	created   time.Time
	lastSeen  time.Time
	expiresAt time.Time
	userAgent string
	ip        string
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
		`INSERT INTO auth_sessions (token_hash, created_at, last_seen, expires_at, user_agent, ip)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		sessionTokenHash(token), now, now, now.Add(ttl),
		truncate(r.UserAgent(), maxUserAgentLen), truncate(GetClientIP(r), maxClientIPLen),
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
	err = authDB.QueryRow(
		`SELECT token_hash, created_at, last_seen, expires_at, user_agent, ip
		 FROM auth_sessions WHERE token_hash=?`, tokenHash,
	).Scan(&s.tokenHash, &s.created, &s.lastSeen, &s.expiresAt, &s.userAgent, &s.ip)
	if err != nil {
		return nil
	}

	now := time.Now()
	if now.After(s.expiresAt) || now.After(s.lastSeen.Add(sessionIdleTTL)) {
		if _, err := authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, tokenHash); err != nil {
			log.Printf("Expired session delete failed: %v", err)
		}
		return nil
	}

	if _, err := authDB.Exec(`UPDATE auth_sessions SET last_seen=? WHERE token_hash=?`, now, tokenHash); err != nil {
		log.Printf("Session last_seen update failed: %v", err)
	}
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
