package backend

import (
	"fmt"
	"os"
)

// RunAdminCLI dispatches offline admin commands. It operates on the auth
// store only, never starts the HTTP server, and exits with a process status
// code. Intended for `docker exec dashboard-backend ./dashboard-backend admin <cmd>`.
func RunAdminCLI(authDBPath string, args []string) int {
	if err := InitAuth(authDBPath); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	defer CloseAuth()

	switch {
	case len(args) == 1 && args[0] == "init":
		err := adminInit()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	case len(args) == 1 && args[0] == "reset":
		err := adminReset()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "Usage: dashboard-backend admin <init|reset>")
		return 2
	}
	return 0
}

// adminInit provisions the first passkey. It refuses when passkeys are
// already enrolled: enrollment never reopens automatically, recovery of a
// lost or compromised account is `admin reset`'s job.
func adminInit() error {
	if hasPasskeys() {
		return fmt.Errorf("passkeys are already enrolled; use 'admin reset' to wipe credentials and re-enroll")
	}
	return issueEnrollmentToken("Passkeys enrolled: none. Enrollment token (single use, valid 5 minutes):")
}

// adminReset invalidates every passkey and session, then issues a fresh
// enrollment token.
func adminReset() error {
	if _, err := authDB.Exec(`DELETE FROM auth_credentials`); err != nil {
		return err
	}
	if _, err := authDB.Exec(`DELETE FROM auth_sessions`); err != nil {
		return err
	}
	if _, err := authDB.Exec(`DELETE FROM enrollment_tokens`); err != nil {
		return err
	}
	return issueEnrollmentToken("All passkeys and sessions invalidated. New enrollment token (single use, valid 5 minutes):")
}

func issueEnrollmentToken(header string) error {
	token, err := IssueEnrollmentToken()
	if err != nil {
		return err
	}
	fmt.Println(header)
	fmt.Println(token)
	return nil
}
