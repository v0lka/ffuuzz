package config

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestAutopilotStartupDefaultAndPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, file, environment string
		present                 bool
		args                    []string
		want                    bool
		origin                  SettingOrigin
	}{
		{name: "default", want: true, origin: SettingOrigin{Source: SettingDefault}},
		{name: "file disables", file: "false", origin: SettingOrigin{Source: SettingFile}},
		{name: "environment", file: "true", environment: "false", present: true, origin: SettingOrigin{Source: SettingEnvironment}},
		{name: "flag enables", file: "false", args: []string{"-autopilot-enabled"}, want: true, origin: SettingOrigin{Source: SettingFlag}},
		{name: "flag disables", file: "true", environment: "true", present: true, args: []string{"-autopilot-enabled=false"}, origin: SettingOrigin{Source: SettingFlag}},
		{name: "empty override", file: "false", present: true, want: true, origin: SettingOrigin{Source: SettingEnvironment, Fallback: true}},
		{name: "invalid override", file: "false", environment: "invalid", present: true, want: true, origin: SettingOrigin{Source: SettingEnvironment, Fallback: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("FFUUZZ_LLM_ENABLED", "false")
			t.Setenv("FFUUZZ_WORKERS", "8")
			t.Setenv("FFUUZZ_RPS", "50")
			t.Setenv("FFUUZZ_AUTOPILOT_ENABLED", tc.environment)
			if !tc.present {
				if err := os.Unsetenv("FFUUZZ_AUTOPILOT_ENABLED"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.file != "" {
				if err := os.WriteFile(".env", []byte("FFUUZZ_AUTOPILOT_ENABLED="+tc.file+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := Load(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.AutopilotEnabled != tc.want || cfg.SettingOrigins["autopilot_enabled"] != tc.origin {
				t.Fatalf("startup precedence: enabled=%v origin=%+v", cfg.AutopilotEnabled, cfg.SettingOrigins["autopilot_enabled"])
			}
			if cfg.LLM.Enabled || cfg.Workers != DefaultConfig().Workers || cfg.RPS != DefaultConfig().RPS {
				t.Fatal("autopilot setting changed manual settings")
			}
		})
	}
	encoded, err := json.Marshal(DefaultConfig())
	if err != nil || !strings.Contains(string(encoded), `"autopilot_enabled":true`) {
		t.Fatal("enabled default is missing", err)
	}
}
