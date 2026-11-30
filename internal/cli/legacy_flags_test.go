package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// In-process calls must return control instead of exiting the embedding process.
func TestLegacyCommandsReturnFlagStatusAndUseConfiguredWriters(t *testing.T) {
	for _, command := range []string{"proxy", "record"} {
		for _, tc := range []struct {
			name string
			args []string
			want int
		}{
			{name: "help", args: []string{"-h"}, want: 0},
			{name: "unknown flag", args: []string{"-not-a-flag"}, want: 2},
			{name: "positional argument", args: []string{"unexpected"}, want: 2},
		} {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				var output, diagnostics bytes.Buffer
				args := append([]string{command}, tc.args...)
				if got := New(&output, &diagnostics).Run(args); got != tc.want {
					t.Fatalf("status = %d, want %d", got, tc.want)
				}
				if output.Len() != 0 || diagnostics.Len() == 0 {
					t.Fatalf("diagnostics bypassed the configured writer: stdout=%q stderr=%q", output.String(), diagnostics.String())
				}
				if tc.name == "help" && !strings.Contains(diagnostics.String(), "Usage of "+command) {
					t.Fatal("help did not describe the selected command")
				}
			})
		}
	}
}

func TestProxyInitializationFailuresReturnWithoutExiting(t *testing.T) {
	t.Setenv("FFUUZZ_PROXY_TOKEN", "")
	t.Setenv("FFUUZZ_TLS_SKIP_VERIFY", "false")
	root := t.TempDir()
	invalidCA := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(invalidCA, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		text string
	}{
		{name: "recorder", args: []string{"-out", root}, text: "failed to initialize recorder"},
		{name: "CA after recorder", args: []string{"-out", filepath.Join(root, "capture.jsonl"), "-cert-dir", invalidCA}, text: "failed to create certstore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			if got := New(&output, &diagnostics).Run(append([]string{"proxy"}, tc.args...)); got != 1 {
				t.Fatalf("initialization failure status = %d, want 1", got)
			}
			if output.Len() != 0 || !strings.Contains(diagnostics.String(), tc.text) {
				t.Fatalf("unexpected diagnostics: stdout=%q stderr=%q", output.String(), diagnostics.String())
			}
		})
	}
}
