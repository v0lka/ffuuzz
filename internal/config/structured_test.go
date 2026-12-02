package config

import "testing"

// Saved values and direct provider construction share one dialect policy.
func TestLLMResponseFormat(t *testing.T) {
	for _, value := range []string{"", "json_object", "json_schema", "text", "JSON_SCHEMA", "private-invalid\nvalue"} {
		t.Run("format_"+value, func(t *testing.T) {
			cfg, errs := ParseSettings(map[string]string{"FFUUZZ_LLM_RESPONSE_FORMAT": value})
			valid := value == "" || value == "json_object" || value == "json_schema" || value == "text"
			if !valid {
				if len(errs) != 1 || errs[0].Field != "llm.response_format" || cfg.LLM.ResponseFormat != "text" {
					t.Fatal("invalid dialect did not retain the safe default")
				}
				return
			}
			want := value
			if want == "" {
				want = "text"
			}
			if len(errs) != 0 || cfg.LLM.ResponseFormat != want {
				t.Fatal("dialect parsing mismatch", errs)
			}
			cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.APIKey = "openai", "fixture", "fixture"
			resolved, err := cfg.LLM.Resolve()
			if err != nil || resolved.ResponseFormat != want {
				t.Fatal("provider construction changed the saved dialect", err)
			}
		})
	}
}
