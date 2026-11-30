package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

// Constructing and selecting profiles performs no discovery or model requests.
func TestLLMRegistrySelection(t *testing.T) {
	global := config.LLMConfig{Enabled: true, Provider: "openai", Model: "global-fixture"}
	named := []config.LLMBackendConfig{{ID: "studio", Config: config.LLMConfig{Enabled: true, Provider: "openai", Model: "local-fixture", APIKey: "PRIVATE_KEY", BaseURL: "http://127.0.0.1:1234/v1", ResponseFormat: "text"}}, {ID: "paused"}}
	r, err := NewRegistry(global, named, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defaultProvider, _ := r.Get("")
	explicit, _ := r.Get("default")
	local, _ := r.Get("studio")
	if defaultProvider != explicit || defaultProvider == local {
		t.Fatal("backend selection did not preserve provider identity")
	}
	// Caller mutations cannot redirect an already accepted provider instance.
	named[0].Config.BaseURL = "https://changed.invalid"
	if local.(*provider).ModelIdentity() != "openai/local-fixture" {
		t.Fatal("provider lost client")
	}
	for _, id := range []string{"paused", "missing", "PRIVATE_BAD_ID"} {
		if p, err := r.Get(id); p != nil || err != ErrBackendUnavailable || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("unknown or disabled profile accepted/disclosed")
		}
	}
	infos := r.Profiles()
	data, _ := json.Marshal(infos)
	if strings.Contains(string(data), "PRIVATE_KEY") || strings.Contains(string(data), "1234") || strings.Contains(string(data), "base_url") {
		t.Fatal("public profile list leaked connection settings")
	}
	infos[0].Model = "tampered"
	if r.Profiles()[0].Model == "tampered" {
		t.Fatal("public list aliases registry state")
	}
	if _, err := NewRegistry(global, []config.LLMBackendConfig{{ID: "default"}}, zerolog.Nop()); err == nil {
		t.Fatal("default profile was replaced")
	}
}
