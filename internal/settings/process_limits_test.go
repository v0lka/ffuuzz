package settings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

// Public patches target the same canonical caps consumed by CLI execution.
func TestProcessCapsRoundTripWithoutChangingLegacySettings(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join(t.TempDir(), ".env")
	const original = "# Legacy values stay distinct\nFFUUZZ_WORKERS=8\nFFUUZZ_RPS=50\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	service := New(path, nil)
	view, err := service.Read(context.Background())
	if err != nil || view.Runtime.MaxWorkers != 32 || view.Runtime.RPS != 200 {
		t.Fatal(view, err)
	}
	workers, rps := 1, 2
	if err := service.Save(context.Background(), Update{ExpectedRevision: &view.Revision, Runtime: &ProcessLimitsUpdate{MaxWorkers: &workers}}); err != nil {
		t.Fatal(err)
	}
	if err := service.Save(context.Background(), Update{Runtime: &ProcessLimitsUpdate{RPS: &rps}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), original) || !strings.Contains(string(data), "FFUUZZ_MAX_WORKERS=1") || !strings.Contains(string(data), "FFUUZZ_GLOBAL_RPS=2") {
		t.Fatal("wrong saved keys", err)
	}
	// Startup publishes canonical provenance and preserves legacy read compatibility.
	t.Setenv("FFUUZZ_MAX_WORKERS", "1")
	t.Setenv("FFUUZZ_GLOBAL_RPS", "2")
	t.Setenv("FFUUZZ_WORKERS", "8")
	t.Setenv("FFUUZZ_RPS", "50")
	cfg, err := config.LoadFile(nil, path)
	if err != nil || cfg.Runtime.MaxWorkers != workers || cfg.Runtime.RPS != rps || cfg.Workers != 8 || cfg.RPS != 50 {
		t.Fatal(cfg, err)
	}
	running, err := New(path, cfg).Runtime(context.Background())
	if err != nil || running.Fields["runtime.max_workers"].Effective != "1" || running.Fields["runtime.rps"].Effective != "2" || running.Fields["runtime.rps"].Source != config.SettingEnvironment {
		t.Fatal(running, err)
	}
}

func TestProcessCapsRejectInvalidPatchWithoutPublication(t *testing.T) {
	for _, invalid := range []ProcessLimitsUpdate{{MaxWorkers: intPtr(0)}, {MaxWorkers: intPtr(1025)}, {RPS: intPtr(0)}, {RPS: intPtr(100001)}} {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte("# unchanged\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := New(path, nil).Save(context.Background(), Update{Runtime: &invalid}); err == nil {
			t.Fatal("invalid process cap accepted")
		}
		data, _ := os.ReadFile(path)
		if string(data) != "# unchanged\n" {
			t.Fatal("invalid update changed file")
		}
	}
}

func intPtr(value int) *int { return &value }
