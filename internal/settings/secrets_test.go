package settings

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSavedConnectionSecretsAreMaskedAndPreserved(t *testing.T) {
	v := BuildView(map[string]string{"FFUUZZ_DATABASE_URI": "postgres://probe:PRIVATE_DB_SECRET@localhost/probe", "FFUUZZ_LLM_API_KEY": "PRIVATE_MODEL_KEY"})
	raw, err := json.Marshal(v)
	if err != nil || strings.Contains(string(raw), "PRIVATE_") || v.DatabaseURI != MaskedAPIKey || v.LLM.APIKey != MaskedAPIKey {
		t.Fatal("saved settings exposed a secret", err)
	}
	if updates := collectUpdates(Update{DatabaseURI: &v.DatabaseURI, LLM: &LLMUpdate{APIKey: &v.LLM.APIKey}}); len(updates) != 0 {
		t.Fatal("masked editor value would replace a saved secret", updates)
	}
	empty := ""
	updates := collectUpdates(Update{DatabaseURI: &empty, LLM: &LLMUpdate{APIKey: &empty}})
	for _, key := range []string{"FFUUZZ_DATABASE_URI", "FFUUZZ_LLM_API_KEY"} {
		if value, ok := updates[key]; !ok || value != "" {
			t.Fatal("explicit clearing was lost", key)
		}
	}
}
