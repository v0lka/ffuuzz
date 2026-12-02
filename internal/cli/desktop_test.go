package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/settings"
)

func TestDesktopSettingsPreserveManagedLoopbackWithExternalTLSValues(t *testing.T) {
	t.Setenv("FFUUZZ_API_ADDRESS", "")
	if err := os.Unsetenv("FFUUZZ_API_ADDRESS"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFUUZZ_API_TOKEN", strings.Repeat("fixture-", 5))
	t.Setenv("FFUUZZ_API_TLS_CERT", "synthetic-external-certificate-must-not-be-read")
	t.Setenv("FFUUZZ_API_TLS_KEY", "")
	profile := t.TempDir()
	path := filepath.Join(profile, ".env")
	const original = "# External profile values stay saved\nFFUUZZ_API_ADDRESS=0.0.0.0:8081\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	active, err := loadDesktopConfig(profile)
	if err != nil {
		t.Fatal(err)
	}
	if active.APIAddress != "127.0.0.1:0" || active.APITLSCert != "" || active.APITLSKey != "" {
		t.Fatal("native listener policy was not selected")
	}
	workers := 16
	if err := settings.New(path, active).Save(context.Background(), settings.Update{Workers: &workers}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), original) || !strings.Contains(string(data), "FFUUZZ_WORKERS=16") {
		t.Fatal("native save changed unrelated profile values or lost the update", err)
	}
}

func TestDesktopHostCommandsBoundedAndConservative(t *testing.T) {
	for _, tc := range []struct {
		name, input   string
		activity      func(context.Context) (bool, error)
		known, active bool
		code          string
	}{
		{name: "preparing", input: `{"schema":1,"type":"activity","id":"check"}`, active: true},
		{name: "busy", input: `{"schema":1,"type":"activity","id":"check"}`, activity: func(context.Context) (bool, error) { return true, nil }, known: true, active: true},
		{name: "idle", input: `{"schema":1,"type":"activity","id":"check"}`, activity: func(context.Context) (bool, error) { return false, nil }, known: true},
		{name: "unavailable", input: `{"schema":1,"type":"activity","id":"check"}`, activity: func(context.Context) (bool, error) { return false, errors.New("private database detail") }},
		{name: "unknown_fields", input: `{"schema":1,"type":"shutdown","command":"rm"}`, code: "INVALID_HOST_COMMAND"},
		{name: "trailing_json", input: `{"schema":1,"type":"shutdown"}{}`, code: "INVALID_HOST_COMMAND"},
		{name: "version", input: `{"schema":2,"type":"shutdown"}`, code: "INVALID_HOST_COMMAND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var output bytes.Buffer
			d := desktopRuntime{output: &output, cancel: cancel, activity: tc.activity}
			d.readCommands(ctx, strings.NewReader(tc.input+"\n"))
			if ctx.Err() == nil {
				t.Fatal("host disconnect did not cancel owned lifetime")
			}
			var event desktopEvent
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
				t.Fatal(err)
			}
			if event.Schema != 1 || event.Code != tc.code || event.Known != tc.known || event.Active != tc.active {
				t.Fatalf("unexpected event: %+v", event)
			}
			if strings.Contains(output.String(), "private") {
				t.Fatal("private cause reached host protocol")
			}
		})
	}
}

// Real fd 1/2 writes have special SIGPIPE behaviour that a bytes.Buffer cannot test.
func TestDesktopBrokenHostPipesStillRunCleanup(t *testing.T) {
	if marker := os.Getenv("FFUUZZ_DESKTOP_PIPE_TEST_MARKER"); marker != "" {
		var ready [1]byte
		if _, err := os.Stdin.Read(ready[:]); err != nil {
			os.Exit(2)
		}
		defer func() {
			file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(3)
			}
			_, err = file.WriteString("cleanup completed")
			if closeErr := file.Close(); err != nil || closeErr != nil {
				os.Exit(3)
			}
			os.Exit(0)
		}()
		New(os.Stdout, os.Stderr).runDesktop([]string{"-unknown-host-flag"})
		return
	}
	marker := filepath.Join(t.TempDir(), "cleanup")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDesktopBrokenHostPipesStillRunCleanup$")
	command.Env = append(os.Environ(), "FFUUZZ_DESKTOP_PIPE_TEST_MARKER="+marker)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = stdout.Close()
	_ = stderr.Close()
	if _, err := stdin.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatal("broken native pipes bypassed cleanup", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("deferred cleanup was not reached", err)
	}
}

func TestDesktopOversizedCommandCancelsWithoutDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := desktopRuntime{output: &bytes.Buffer{}, cancel: cancel, activity: func(context.Context) (bool, error) { t.Fatal("oversized command dispatched"); return false, nil }}
	d.readCommands(ctx, strings.NewReader(strings.Repeat("x", 5000)))
	if ctx.Err() == nil {
		t.Fatal("oversized control input did not cancel")
	}
}

func TestDesktopReadyRequiresAuthenticatedOwnHealth(t *testing.T) {
	const token = "private-per-run-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitDesktopReady(ctx, server.URL, token, make(chan error)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	cause := errors.New("runtime rejected ownership")
	done <- cause
	if err := waitDesktopReady(ctx, server.URL, token, done); !errors.Is(err, cause) {
		t.Fatalf("early runtime failure lost: %v", err)
	}
}
