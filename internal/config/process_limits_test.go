package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Canonical process caps retain precedence independently of legacy scalar settings.
func TestProcessCapOriginsAndLegacyCompatibility(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, key := range []string{"FFUUZZ_MAX_WORKERS", "FFUUZZ_GLOBAL_RPS", "FFUUZZ_WORKERS", "FFUUZZ_RPS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(".env"), []byte("FFUUZZ_MAX_WORKERS=7\nFFUUZZ_GLOBAL_RPS=11\nFFUUZZ_WORKERS=8\nFFUUZZ_RPS=50\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFUUZZ_GLOBAL_RPS", "13")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.MaxWorkers != 7 || cfg.Runtime.RPS != 13 || cfg.Workers != 8 || cfg.RPS != 50 {
		t.Fatal("process caps and legacy settings were conflated", cfg.Runtime)
	}
	if cfg.SettingOrigins["runtime.max_workers"].Source != SettingFile || cfg.SettingOrigins["runtime.rps"].Source != SettingEnvironment {
		t.Fatal("process cap provenance is wrong", cfg.SettingOrigins)
	}
}

func TestProcessCapsKeepStrictStartupBounds(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"FFUUZZ_MAX_WORKERS", ""}, {"FFUUZZ_MAX_WORKERS", "0"}, {"FFUUZZ_MAX_WORKERS", "1025"},
		{"FFUUZZ_GLOBAL_RPS", ""}, {"FFUUZZ_GLOBAL_RPS", "0"}, {"FFUUZZ_GLOBAL_RPS", "100001"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv(tc.key, tc.value)
			if _, err := Load(nil); err == nil {
				t.Fatal("invalid explicit process cap accepted")
			}
		})
	}
}
