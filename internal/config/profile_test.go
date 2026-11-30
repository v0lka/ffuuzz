package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadExplicitProfileWithoutWorkingDirectoryEnv(t *testing.T) {
	t.Setenv("FFUUZZ_WORKERS", "")
	if err := os.Unsetenv("FFUUZZ_WORKERS"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "profile.env")
	if err := os.WriteFile(file, []byte("FFUUZZ_WORKERS=3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(nil, file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != 3 || cfg.SettingOrigins["workers"].Source != SettingFile {
		t.Fatal("selected file was not the profile source")
	}
	t.Setenv("FFUUZZ_WORKERS", "5")
	cfg, err = LoadFile([]string{"-a", "127.0.0.1:45678"}, file)
	if err != nil {
		t.Fatal(err)
	}
	// The selected file changes neither inherited settings nor CLI precedence.
	if cfg.Workers != 5 || cfg.APIAddress != "127.0.0.1:45678" || cfg.SettingOrigins["api_address"].Source != SettingFlag {
		t.Fatal("startup precedence changed")
	}
}
