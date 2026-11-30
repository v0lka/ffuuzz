package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Resolve credentials locally, keeping profile JSON and diagnostics secret-free.
func TestLLMBackendProfiles(t *testing.T) {
	raw := `[{"id":"studio","enabled":true,"provider":"openai","model":"openai/gpt-oss-20b","base_url":"http://127.0.0.1:1234/v1","response_format":"text","api_key_env":"STUDIO_KEY","timeout":"5m","max_tokens":4096}]`
	profiles, err := ParseLLMBackends(raw, func(key string) (string, bool) {
		if key != "STUDIO_KEY" {
			t.Fatal("unexpected lookup")
		}
		return "PRIVATE_KEY", true
	})
	if err != nil || len(profiles) != 1 {
		t.Fatal("valid profiles rejected", err)
	}
	cfg := profiles[0].Config
	if cfg.APIKey != "PRIVATE_KEY" || cfg.Timeout != 5*time.Minute || cfg.ResponseFormat != "text" || cfg.ContextTokens != 8192 || !cfg.Enabled {
		t.Fatal("profile resolution changed settings")
	}
	data, _ := json.Marshal(Config{LLMBackends: profiles})
	if strings.Contains(string(data), "PRIVATE_KEY") || strings.Contains(string(data), "studio") {
		t.Fatal("private profile collection was serialized")
	}
	for _, raw := range []string{
		`null`, `{}`, `[] {}`, `[{"id":"default"}]`, `[{"id":"PRIVATE_BAD_ID"}]`,
		`[{"id":"a","id":"b","provider":"openai","model":"x"}]`,
		`[{"ID":"a","provider":"openai","model":"x"}]`,
		`[{"id":"a","provider":"openai","model":"x","enabled":null}]`,
		`[{"id":"a","provider":"openai","model":"x"},{"id":"a","provider":"openai","model":"x"}]`,
		`[{"id":"a","provider":"anthropic","model":"x","enabled":true}]`,
		`[{"id":"a","provider":"openai","model":"x","api_key":"PRIVATE_KEY"}]`,
		`[{"id":"a","provider":"openai","model":"x","api_key_env":"PRIVATE_INVALID\n"}]`,
		`[{"id":"a","provider":"openai","model":"x","timeout":"PRIVATE_BAD_TIMEOUT"}]`,
		`[{"id":"a","provider":"openai","model":"x","base_url":"http://user:PRIVATE_PASS@localhost"}]`,
		strings.Repeat(" ", 64<<10) + "[]",
	} {
		if profiles, err := ParseLLMBackends(raw, nil); err == nil || profiles != nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("invalid profile accepted or disclosed", raw)
		}
	}
	if profiles, err := ParseLLMBackends(`[{"id":"paused","provider":"openai","model":"x","enabled":false}]`, nil); err != nil || profiles[0].Config.APIKey != "" {
		t.Fatal("disabled profile requires a secret or retains dummy authentication")
	}
}
