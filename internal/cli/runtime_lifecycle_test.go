package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/app"
	"github.com/rs/zerolog"
)

type lifecycleDiagnosticDatabase struct{ cause error }

func (d lifecycleDiagnosticDatabase) Close() error { return d.cause }

func TestShutdownProgressLoggerUsesOnlySafeLifecycleMetadata(t *testing.T) {
	var output bytes.Buffer
	observe := shutdownProgressLogger(zerolog.New(&output))
	private := errors.New("PRIVATE_SQL_PASSWORD_AND_PROFILE_PATH")
	err := app.Cleanup(context.Background(), app.Components{Database: lifecycleDiagnosticDatabase{private}, OnShutdownProgress: observe})
	if !errors.Is(err, private) || strings.Contains(output.String(), "PRIVATE_") {
		t.Fatal("progress diagnostics lost or disclosed the private close cause", output.String())
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatal("unexpected progress record count", output.String())
	}
	for i, phase := range []string{"components", "database", "complete"} {
		var entry map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &entry); err != nil {
			t.Fatal(err)
		}
		if len(entry) != 7 || entry["level"] != "info" || entry["component"] != "runtime" || entry["stage"] != "shutdown" || entry["phase"] != phase || entry["extended_drain"] != false || entry["message"] != "application shutdown progress" {
			t.Fatal("unexpected shutdown diagnostics", entry)
		}
		if elapsed, ok := entry["elapsed_ms"].(float64); !ok || elapsed < 0 {
			t.Fatal("elapsed time missing", entry)
		}
	}
}

func TestShutdownProgressLoggerWarnsForExtendedDrain(t *testing.T) {
	var output bytes.Buffer
	observe := shutdownProgressLogger(zerolog.New(&output))
	observe(app.ShutdownProgress{Phase: "browser_capture", Elapsed: 1500 * time.Millisecond, Extended: true})
	observe(app.ShutdownProgress{Phase: "complete", Elapsed: 2 * time.Second, Extended: true})
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	for i, level := range []string{"warn", "info"} {
		var entry map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &entry); err != nil || entry["level"] != level || entry["extended_drain"] != true || entry["elapsed_ms"] != []float64{1500, 2000}[i] {
			t.Fatal("extended drain diagnostics are misleading", entry, err)
		}
	}
}
