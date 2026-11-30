package controlapi

import (
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestCampaignConfigViewMasksKeysWithoutChangingExecution(t *testing.T) {
	config := model.CampaignConfig{Mutations: model.MutationConfig{AuthHMACKey: "PRIVATE_HMAC", AuthConfusionKey: "PRIVATE_CONFUSION"}}
	view := Config(config, "revision")
	raw, err := json.Marshal(view)
	if err != nil || strings.Contains(string(raw), "PRIVATE_") || view.ConfigRevision != "revision" {
		t.Fatal("public campaign config exposed a key or lost its revision", err)
	}
	if view.Mutations.AuthHMACKey != model.MaskedSecretValue || view.Mutations.AuthConfusionKey != model.MaskedSecretValue || config.Mutations.AuthHMACKey != "PRIVATE_HMAC" {
		t.Fatal("private execution settings changed")
	}
}
