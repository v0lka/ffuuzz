package cli

import (
	"encoding/json"
	"testing"

	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"github.com/rs/zerolog"
)

const autopilotControlledHTTPContextTokens = 32768

// These deterministic HTTP/triage/report acceptance fixtures retain their
// original 32k synthetic model window. They test the real application pipeline,
// not GPT-OSS quality at the separately configured real-model 8k window. Task
// budgets, output allowance, role/page limits and target effects stay unchanged.
func autopilotControlledHTTPProfile(t *testing.T, id, modelName, baseURL string) []byte {
	t.Helper()
	raw, err := json.Marshal([]map[string]any{{"id": id, "enabled": true, "provider": "openai", "model": modelName, "base_url": baseURL, "max_tokens": 2048, "context_tokens": autopilotControlledHTTPContextTokens, "timeout": "15s"}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAutopilotControlledHTTPProfilesKeepTheirDeclared32kWindow(t *testing.T) {
	for _, id := range []string{"product-http", "product-finding"} {
		raw := autopilotControlledHTTPProfile(t, id, "autopilot-"+id, "http://127.0.0.1:1/v1")
		profiles, err := config.ParseLLMBackends(string(raw), nil)
		if err != nil || len(profiles) != 1 || profiles[0].Config.ContextTokens != 32768 || profiles[0].Config.MaxTokens != 2048 {
			t.Fatal("controlled HTTP fixture lost its explicit context/output contract", id, err)
		}
		registry, err := llm.NewRegistry(config.DefaultConfig().LLM, profiles, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		caller, err := registry.Agent(id, llm.AgentOptions{RequireExplicitFinish: true})
		if err != nil || caller == nil || caller.ContextLimit() != 32768 || caller.OutputLimit() != 2048 {
			t.Fatal("actual named-backend caller ignored the controlled fixture window", id, err)
		}
	}
	if config.DefaultConfig().LLM.ContextTokens != 8192 {
		t.Fatal("declaring a controlled fixture context changed the application's 8k default")
	}
}
