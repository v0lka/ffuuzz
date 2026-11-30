package config

import (
	"strings"
	"testing"
)

func TestLLMContextDefaultAndExplicitBackendResolution(t *testing.T) {
	if DefaultConfig().LLM.ContextTokens != 8192 {
		t.Fatal("loaded-context default changed without explicit configuration")
	}
	for _, limit := range []int{0, 8192, 16384} {
		resolved, err := (LLMConfig{Enabled: true, Model: "local-fixture", ContextTokens: limit, MaxTokens: 2048}).Resolve()
		want := limit
		if want == 0 {
			want = 8192
		}
		if err != nil || resolved.ContextTokens != want || resolved.MaxTokens != 2048 {
			t.Fatal("context resolution changed the explicit loaded cap/output", resolved, err)
		}
	}
	for _, raw := range []string{`[{"id":"small","model":"local","context_tokens":4096,"max_tokens":4096}]`, `[{"id":"bad","model":"local","context_tokens":0}]`, `[{"id":"bad","model":"local","context_tokens":2000001}]`, `[{"id":"bad","model":"local","context_tokens":null}]`} {
		if profiles, err := ParseLLMBackends(raw, nil); err == nil || profiles != nil {
			t.Fatal("invalid loaded context was accepted", raw, profiles)
		}
	}
	profiles, err := ParseLLMBackends(`[{"id":"small","model":"local","context_tokens":8192,"max_tokens":2048},{"id":"large","model":"local","context_tokens":16384,"max_tokens":2048}]`, nil)
	if err != nil || profiles[0].Config.ContextTokens != 8192 || profiles[1].Config.ContextTokens != 16384 {
		t.Fatal("per-backend context limits were not retained", profiles, err)
	}
}

func TestLLMContextStartupPrecedenceAndInvalidValues(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FFUUZZ_LLM_CONTEXT_TOKENS", "16384")
	cfg, err := Load([]string{"-llm-context-tokens=8192"})
	if err != nil || cfg.LLM.ContextTokens != 8192 || cfg.SettingOrigins["llm.context_tokens"].Source != SettingFlag {
		t.Fatal("explicit context flag did not override the environment", err)
	}
	for _, value := range []string{"0", "-1", "2000001", "PRIVATE_INVALID_CONTEXT"} {
		t.Setenv("FFUUZZ_LLM_CONTEXT_TOKENS", value)
		if _, err := Load(nil); err == nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("invalid configured context silently fell back or leaked input", err)
		}
	}
}
