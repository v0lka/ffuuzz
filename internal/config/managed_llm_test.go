package config

import (
	"ffuuzz/internal/localmodel"
	"testing"
	"time"
)

func TestManagedModelIDMatchesReviewedEngineCatalog(t *testing.T) {
	c := DefaultConfig().LLM
	c.Mode = "managed"
	resolved, err := c.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	catalog := localmodel.Catalog()
	if len(catalog) != 1 || resolved.ManagedModel != localmodel.ModelID || resolved.Model != catalog[0].ID || c.ManagedModel != catalog[0].ID {
		t.Fatal("configuration and reviewed engine catalog disagree")
	}
}

func TestManagedModelUsesReviewedFrozenProfile(t *testing.T) {
	c := DefaultConfig().LLM
	c.Enabled = true
	c.Mode = "managed"
	c.Model = "previous-external-model"
	r, err := c.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if r.ManagedModel != "qwen3.5-9b-q5_k_m" || r.Model != r.ManagedModel || r.ContextTokens != 16384 || r.MaxTokens != 2048 || r.Timeout != 90*time.Second || r.ContextPreflight != "llama_cpp" {
		t.Fatal(r)
	}
	if c.Model != "previous-external-model" {
		t.Fatal("mutated original config")
	}
}

func TestUnknownManagedCatalogOrModeIsRejected(t *testing.T) {
	for _, values := range []map[string]string{{"FFUUZZ_LLM_MODE": "unknown"}, {"FFUUZZ_LLM_MANAGED_MODEL": "unknown"}} {
		if _, errs := ParseSettings(values); len(errs) != 1 {
			t.Fatal("unknown model/mode accepted", errs)
		}
	}
	profiles, err := ParseLLMBackends(`[{"id":"local","enabled":true,"mode":"managed","managed_model":"qwen3.5-9b-q5_k_m"}]`, nil)
	if err != nil || len(profiles) != 1 || profiles[0].Config.Model != "qwen3.5-9b-q5_k_m" {
		t.Fatal(profiles, err)
	}
	if _, err := ParseLLMBackends(`[{"id":"local","mode":"managed","managed_model":"other"}]`, nil); err == nil {
		t.Fatal("unreviewed named model accepted")
	}
}

func TestLegacyLocalProfileRemainsExternal(t *testing.T) {
	r, err := (LLMConfig{Enabled: true, Model: "existing-local-model"}).Resolve()
	if err != nil || r.Mode != "external" || r.Model != "existing-local-model" {
		t.Fatal(r, err)
	}
}
