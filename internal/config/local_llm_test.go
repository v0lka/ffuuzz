package config

import "testing"

// Unsupported provider protocols still require explicit repair.
func TestLoadRejectsInvalidLocalLLMSettings(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"FFUUZZ_LLM_PROVIDER", "ollama"},
		{"FFUUZZ_LLM_PROVIDER", "anthropic"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if cfg, err := Load(nil); err == nil || cfg != nil {
				t.Fatal("invalid local configuration silently fell back to another model")
			}
		})
	}
}

func TestLoadAcceptsCloudLLMSettings(t *testing.T) {
	t.Setenv("FFUUZZ_LLM_PROVIDER", "openai")
	t.Setenv("FFUUZZ_LLM_BASE_URL", "https://api.example.invalid/v1")
	cfg, err := Load(nil)
	if err != nil || cfg.LLM.BaseURL != "https://api.example.invalid/v1" {
		t.Fatal("cloud endpoint rejected", err)
	}
}
