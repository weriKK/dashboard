package backend

import (
	"encoding/hex"
	"encoding/json"
	"log"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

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
		log.Printf("Credential marshal failed: %v", err)
		return
	}
	if _, err := authDB.Exec(`UPDATE auth_credentials SET cred_json=? WHERE cred_id=?`,
		string(credJSON), hex.EncodeToString(cred.ID)); err != nil {
		log.Printf("Credential update failed: %v", err)
	}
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
