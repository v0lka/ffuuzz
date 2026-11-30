package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Provenance is captured before dotenv changes the process environment.
func TestSettingOriginsRespectEnvironmentAndExplicitFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	file := "FFUUZZ_WORKERS=11\nFFUUZZ_RPS=7\nFFUUZZ_LLM_MODEL=file-model\n"
	if err := os.WriteFile(filepath.Join(".env"), []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range SettingFields() {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FFUUZZ_WORKERS", "13")
	t.Setenv("FFUUZZ_REQ_TIMEOUT", "invalid")
	// The loader sets absent file variables; restore them after this test.
	cfg, err := Load([]string{"-llm-model", "flag-model"})
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]SettingOrigin{
		"workers": {Source: SettingEnvironment}, "rps": {Source: SettingFile}, "llm.model": {Source: SettingFlag}, "req_timeout": {Source: SettingEnvironment, Fallback: true}, "max_body_bytes": {Source: SettingDefault},
	} {
		if got := cfg.SettingOrigins[field]; got != want {
			t.Errorf("%s: %+v want %+v", field, got, want)
		}
	}
	if cfg.Workers != 13 || cfg.RPS != 7 || cfg.LLM.Model != "flag-model" {
		t.Fatal("precedence changed")
	}
}

// A present empty environment value prevents dotenv from supplying that setting.
func TestSettingOriginsExposeEmptyEnvironmentOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env", []byte("FFUUZZ_WORKERS=17\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFUUZZ_WORKERS", "")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != DefaultConfig().Workers || cfg.SettingOrigins["workers"] != (SettingOrigin{Source: SettingEnvironment, Fallback: true}) {
		t.Fatal(cfg.Workers, cfg.SettingOrigins["workers"])
	}
}
