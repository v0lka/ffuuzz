package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/logging"
)

// Recovery logs retain safe categories without exposing private error text.
func TestAutopilotRecoveryErrorKeepsDiagnosticsPrivate(t *testing.T) {
	private := errors.New("PRIVATE_SQL_CANARY /PRIVATE_PATH_CANARY password=PRIVATE_PASSWORD_CANARY")
	for _, tt := range []struct {
		name     string
		cause    error
		category string
	}{
		{"unknown", private, "FAILED"},
		{"ownership", fmt.Errorf("recovery: %w", errors.Join(contract.ErrOwnership, private)), "OWNERSHIP_UNAVAILABLE"},
		{"timeout", fmt.Errorf("recovery: %w", errors.Join(context.DeadlineExceeded, private)), "TIMEOUT"},
		{"canceled", errors.Join(context.Canceled, private), "CANCELED"},
		{"limit", errors.Join(contract.ErrLimit, private), "LIMIT"},
		{"ownership timeout", errors.Join(contract.ErrOwnership, context.DeadlineExceeded, private), "TIMEOUT"},
		{"ownership canceled", errors.Join(contract.ErrOwnership, context.Canceled, private), "CANCELED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var diagnostic bytes.Buffer
			b := runtimeBuilder{logger: logging.New(&diagnostic)}
			err := b.autopilotRecoveryError(tt.cause)
			if err == nil || err.Error() != "application initialization failed" {
				t.Fatal("unexpected startup error")
			}
			var entry map[string]any
			if err := json.Unmarshal(diagnostic.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if entry["level"] != "error" || entry["component"] != "autopilot" || entry["stage"] != "recovery" || entry["category"] != tt.category || entry["message"] != "autopilot recovery failed" {
				t.Fatal("missing safe recovery diagnostics", entry)
			}
			if _, exists := entry["error"]; exists {
				t.Fatal("dependency error was rendered")
			}
			b.logger.Error().Err(err).Msg("application initialization failed")
			if strings.Contains(diagnostic.String(), "PRIVATE_") || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("private recovery cause escaped")
			}
		})
	}
}
