package mcp

import (
	"testing"

	"ffuuzz/internal/model"
)

// Embedded clients receive validation before a receipt can admit campaign work.
func TestSDKRejectsInvalidOperatorsBeforeCampaignCreation(t *testing.T) {
	s, campaigns, _, _ := fixture(t)
	c := client(t, s)
	args := map[string]any{"request_key": "invalid-operators", "name": "invalid operators",
		"recording_ids": []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
		"config": model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://target.invalid"},
			Limits:    model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000},
			Mutations: model.MutationConfig{PathQuery: true, URI: []string{"not_a_real_operator"}}}}
	if result := call(t, c, "create_campaign", args); !result.IsError {
		t.Fatal("invalid operator was admitted as background work", result)
	}
	campaigns.mu.Lock()
	defer campaigns.mu.Unlock()
	if campaigns.creates != 0 || campaigns.starts != 0 {
		t.Fatal("invalid operator reached the campaign backend")
	}
}
