package cli

import (
	"bytes"
	"strings"
	"testing"
)

// Both entry points must keep credentials out of stdout and stderr on failure.
func TestDatabaseStartupFailureDoesNotExposeCredentials(t *testing.T) {
	t.Chdir(t.TempDir())
	const secret = "CLI_DATABASE_PASSWORD_CANARY"
	for _, command := range []string{"serve", "mcp"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := New(&stdout, &stderr).Run([]string{command, "-d", "postgres://audit:" + secret + "@%zz/database"})
			if code != 1 || stdout.Len() != 0 || strings.Contains(stderr.String(), secret) {
				t.Fatal("database startup did not fail privately", code)
			}
			if !strings.Contains(stderr.String(), "database startup failed") {
				t.Fatal("expected a safe database diagnostic")
			}
		})
	}
}
