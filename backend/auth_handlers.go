package backend

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// ============================================================================
// HTTP handlers
// ============================================================================

// HandleAuthLogout destroys the current session and clears the cookie.
func HandleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if _, err := authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, sessionTokenHash(cookie.Value)); err != nil {
			log.Printf("Session logout delete failed: %v", err)
		}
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
		if _, err := authDB.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, req.ID); err != nil {
			log.Printf("Session revoke delete failed: %v", err)
			writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "revoke failed"})
			return
		}
		writeAuthJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listSessions(w http.ResponseWriter, r *http.Request) {
	current := sessionFromRequest(r)

	rows, err := authDB.Query(
		`SELECT token_hash, created_at, last_seen, expires_at, user_agent, ip
		 FROM auth_sessions ORDER BY last_seen DESC`)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()

	type sessionInfo struct {
		ID        string `json:"id"`
		Created   string `json:"created"`
		LastSeen  string `json:"lastSeen"`
		ExpiresAt string `json:"expiresAt"`
		UserAgent string `json:"userAgent"`
		IP        string `json:"ip"`
		Current   bool   `json:"current"`
	}
	sessions := []sessionInfo{}
	for rows.Next() {
		var s sessionInfo
		var created, lastSeen, expiresAt time.Time
		if err := rows.Scan(&s.ID, &created, &lastSeen, &expiresAt, &s.UserAgent, &s.IP); err != nil {
			continue
		}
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
