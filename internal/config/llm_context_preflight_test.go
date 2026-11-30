package config

import (
	"os"
	"strings"
	"testing"
)

func TestLLMContextPreflightResolution(t *testing.T) {
	if DefaultConfig().LLM.ContextPreflight != "estimate" {
		t.Fatal("exact context checking must remain an explicit opt-in")
	}
	for _, mode := range []string{"", "estimate", "llama_cpp"} {
		want := mode
		if want == "" {
			want = "estimate"
		}
		resolved, err := (LLMConfig{Enabled: true, Model: "local-fixture", ContextPreflight: mode}).Resolve()
		if err != nil || resolved.ContextPreflight != want {
			t.Fatal("context preflight mode did not resolve", mode, resolved.ContextPreflight, err)
		}
		parsed, fields := ParseSettings(map[string]string{"FFUUZZ_LLM_CONTEXT_PREFLIGHT": mode})
		if len(fields) != 0 || parsed.LLM.ContextPreflight != want {
			t.Fatal("saved setting disagrees with provider resolution", fields)
		}
	}
	for _, mode := range []string{"LLAMA_CPP", "llama.cpp", " estimate", "llama_cpp ", "PRIVATE_INVALID_MODE", "estimate\n"} {
		_, err := (LLMConfig{Model: "local-fixture", ContextPreflight: mode}).Resolve()
		parsed, fields := ParseSettings(map[string]string{"FFUUZZ_LLM_CONTEXT_PREFLIGHT": mode})
		if err == nil || strings.Contains(err.Error(), "PRIVATE_") || len(fields) != 1 || fields[0].Field != "llm.context_preflight" || parsed.LLM.ContextPreflight != "estimate" {
			t.Fatal("invalid context preflight accepted or disclosed", fields, err)
		}
	}
}

func TestLLMContextPreflightNamedBackends(t *testing.T) {
	profiles, err := ParseLLMBackends(`[{"id":"studio","model":"local"},{"id":"native","model":"local","context_preflight":"llama_cpp"},{"id":"reset","model":"local","context_preflight":""}]`, nil)
	if err != nil || len(profiles) != 3 || profiles[0].Config.ContextPreflight != "estimate" || profiles[1].Config.ContextPreflight != "llama_cpp" || profiles[2].Config.ContextPreflight != "estimate" {
		t.Fatal("named backend preflight modes were not retained", profiles, err)
	}
	for _, raw := range []string{
		`[{"id":"bad","model":"local","context_preflight":"PRIVATE_INVALID_MODE"}]`,
		`[{"id":"bad","model":"local","context_preflight":"LLAMA_CPP"}]`,
		`[{"id":"bad","model":"local","context_preflight":"llama_cpp "}]`,
		`[{"id":"bad","model":"local","context_preflight":null}]`,
		`[{"id":"bad","model":"local","context_preflight":true}]`,
		`[{"id":"bad","model":"local","Context_Preflight":"llama_cpp"}]`,
		`[{"id":"bad","model":"local","context_preflight":"estimate","context_preflight":"llama_cpp"}]`,
	} {
		if profiles, err := ParseLLMBackends(raw, nil); err == nil || profiles != nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("invalid named context preflight accepted or disclosed", err)
		}
	}
}

func TestLLMContextPreflightStartupPrecedence(t *testing.T) {
	t.Chdir(t.TempDir())
	const key = "FFUUZZ_LLM_CONTEXT_PREFLIGHT"
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".env", []byte(key+"=llama_cpp\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(nil)
	if err != nil || cfg.LLM.ContextPreflight != "llama_cpp" || cfg.SettingOrigins["llm.context_preflight"].Source != SettingFile {
		t.Fatal("saved context preflight was not loaded", err)
	}
	t.Setenv(key, "estimate")
	cfg, err = Load(nil)
	if err != nil || cfg.LLM.ContextPreflight != "estimate" || cfg.SettingOrigins["llm.context_preflight"].Source != SettingEnvironment {
		t.Fatal("environment did not override saved preflight", err)
	}
	cfg, err = Load([]string{"-llm-context-preflight=llama_cpp"})
	if err != nil || cfg.LLM.ContextPreflight != "llama_cpp" || cfg.SettingOrigins["llm.context_preflight"].Source != SettingFlag {
		t.Fatal("explicit preflight flag did not override environment", err)
	}
	cfg, err = Load([]string{"-llm-context-preflight="})
	if err != nil || cfg.LLM.ContextPreflight != "estimate" || cfg.SettingOrigins["llm.context_preflight"].Source != SettingFlag {
		t.Fatal("empty flag did not truthfully reset to the estimated default", err)
	}
	for _, value := range []string{"PRIVATE_INVALID_MODE", "LLAMA_CPP", " llama_cpp"} {
		t.Setenv(key, value)
		if cfg, err := Load(nil); cfg != nil || err == nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("invalid environment preflight silently fell back or disclosed input", err)
		}
	}
	t.Setenv(key, "estimate")
	if cfg, err := Load([]string{"-llm-context-preflight=PRIVATE_INVALID_MODE"}); cfg != nil || err == nil || strings.Contains(err.Error(), "PRIVATE_") {
		t.Fatal("invalid preflight flag silently fell back or disclosed input", err)
	}
}
