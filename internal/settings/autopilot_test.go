package settings

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/config"
)

func TestAutopilotRuntimeOptInIsReadOnlyAndImmutable(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := config.DefaultConfig()
		cfg.AutopilotEnabled = enabled
		cfg.SettingOrigins = map[string]config.SettingOrigin{"autopilot_enabled": {Source: config.SettingFlag}}
		path := filepath.Join(t.TempDir(), ".env")
		service := New(path, cfg)
		cfg.AutopilotEnabled = !enabled
		if err := os.WriteFile(path, []byte("FFUUZZ_AUTOPILOT_ENABLED=true\n"), 0600); err != nil {
			t.Fatal(err)
		}
		view, err := service.Runtime(context.Background())
		want := "false"
		if enabled {
			want = "true"
		}
		if err != nil || !view.RestartRequired || view.Fields["autopilot_enabled"] != (RuntimeField{Effective: want, Source: config.SettingFlag}) {
			t.Fatalf("startup observation changed: %+v %v", view, err)
		}
	}
	for _, text := range []string{`{"autopilot_enabled":true}`, `{"AUTOPILOT_ENABLED":false}`, `{"autopilot_enabled":null}`, `{"autopilot_enabled":false,"autopilot_enabled":true}`} {
		var update Update
		if err := json.Unmarshal([]byte(text), &update); err == nil {
			t.Fatal("startup-only setting accepted as a saved edit", text)
		}
	}
}
