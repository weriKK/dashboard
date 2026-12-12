package backend

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log"
	"time"
)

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
	if _, err := authDB.Exec(`DELETE FROM enrollment_tokens WHERE expires_at < ?`, now); err != nil {
		log.Printf("Enrollment token purge failed: %v", err)
	}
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
	n, err := res.RowsAffected()
	if err != nil {
		log.Printf("Enrollment token consume RowsAffected failed: %v", err)
		return false
	}
	return n == 1
}
