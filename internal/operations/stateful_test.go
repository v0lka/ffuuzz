package operations

import (
	"bytes"
	"testing"

	"ffuuzz/internal/model"
)

// Saved binding scalars may hold credentials even when their JSON key is generic.
func TestStatefulMetadataRedaction(t *testing.T) {
	data, err := SanitizeJSON(model.ReplayState{Step: "step-1", Bindings: []model.ValueBinding{{
		ProducerStep: "step-0", RecordedValue: "credential-only-in-binding",
		Source: model.ValueRef{Location: "json", Key: "/access_token"},
		Target: model.ValueRef{Location: "header", Key: "Authorization", Prefix: "Bearer "},
	}}})
	if err != nil || bytes.Contains(data, []byte("credential-only-in-binding")) || !bytes.Contains(data, []byte("[redacted]")) || !bytes.Contains(data, []byte("step-0")) {
		t.Fatal("binding metadata leaked a recorded credential")
	}
}

func TestStatefulConfigurationValidation(t *testing.T) {
	base := model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://example.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
	for _, n := range []int{-1, 129} {
		cfg := base
		cfg.Mutations.DependencyInference = true
		cfg.Mutations.MaxSequenceLen = n
		if err := ValidateCampaignConfig(&cfg); err == nil {
			t.Fatal("unbounded stateful sequence accepted")
		}
	}
	base.Mutations.DependencyInference = true
	if err := ValidateCampaignConfig(&base); err != nil {
		t.Fatal("supported inference switch rejected:", err)
	}
	base.Mutations.StateMachine = true
	if err := ValidateCampaignConfig(&base); err == nil {
		t.Fatal("exploration accepted without sequence replay")
	}
	base.Mutations.Sequence = true
	if err := ValidateCampaignConfig(&base); err != nil {
		t.Fatal("supported exploration rejected", err)
	}
}

// REST and MCP share explicit validation and advertise the same operator catalog.
func TestSemanticSequenceConfiguration(t *testing.T) {
	base := model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://example.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
	for _, flags := range []struct{ sequence, inference bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		cfg := base
		cfg.Mutations = model.MutationConfig{Sequence: flags.sequence, DependencyInference: flags.inference, Seq: []string{"replay_cleanup"}}
		if err := ValidateCampaignConfig(&cfg); (err == nil) != (flags.sequence && flags.inference) {
			t.Fatal("semantic operation prerequisites not enforced", err)
		}
	}
	base.Mutations.Seq = []string{"state_explore"}
	if err := ValidateCampaignConfig(&base); err == nil {
		t.Fatal("exploration operator accepted without its prerequisites")
	}
}

// The API and MCP reject contradictory switches and out-of-range graph budgets.
func TestStateExplorationConfiguration(t *testing.T) {
	base := model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://example.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Sequence: true, DependencyInference: true, StateMachine: true, Seq: []string{"state_explore"}}}
	if err := ValidateCampaignConfig(&base); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"sequence", "inference", "switch", "filter", "states", "edges", "depth", "models", "disabled_limits"} {
		cfg := base
		switch kind {
		case "sequence":
			cfg.Mutations.Sequence = false
		case "inference":
			cfg.Mutations.DependencyInference = false
		case "switch":
			cfg.Mutations.StateMachine = false
		case "filter":
			cfg.Mutations.Seq = []string{"drop_setup"}
		case "states":
			cfg.Mutations.StateMachineLimits.MaxStates = 257
		case "edges":
			cfg.Mutations.StateMachineLimits.MaxTransitions = 1025
		case "depth":
			cfg.Mutations.StateMachineLimits.MaxDepth = 33
		case "models":
			cfg.Mutations.StateMachineLimits.MaxModels = -1
		case "disabled_limits":
			cfg.Mutations.StateMachine = false
			cfg.Mutations.Seq = nil
			cfg.Mutations.StateMachineLimits.MaxDepth = 4
		}
		if err := ValidateCampaignConfig(&cfg); err == nil {
			t.Fatal("invalid exploration config accepted", kind)
		}
	}
}
