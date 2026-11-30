package operations

import (
	"encoding/json"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// Public wire fields must reject bad filters even outside the interactive UI.
func TestCampaignRejectsInvalidOperatorFilters(t *testing.T) {
	for _, category := range mutate.OperatorCategories() {
		if category.OperatorsField == "" {
			continue
		}
		for name, filter := range map[string][]string{"unknown": {"not_a_real_operator"}, "duplicate": {category.Operators[0].Name, category.Operators[0].Name}} {
			t.Run(category.ID+"/"+name, func(t *testing.T) {
				cfg := operatorContractConfig()
				data, err := json.Marshal(map[string]any{category.OperatorsField: filter})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &cfg.Mutations); err != nil {
					t.Fatal(err)
				}
				if err := ValidateCampaignConfig(&cfg); err == nil {
					t.Fatal("invalid operator filter passed campaign preparation", category.ID, filter)
				}
			})
		}
	}
}

// Every advertised operator remains usable when its declared prerequisites exist.
func TestCampaignAcceptsAdvertisedOperators(t *testing.T) {
	for _, category := range mutate.OperatorCategories() {
		if category.OperatorsField == "" {
			continue
		}
		for _, op := range category.Operators {
			t.Run(category.ID+"/"+op.Name, func(t *testing.T) {
				cfg := operatorContractConfig()
				cfg.Mutations = model.MutationConfig{Sequence: true, DependencyInference: true,
					AllowMalformedHeaders: true, AllowMalformedJSON: true, AllowMalformedMultipart: true, AllowMalformedEncoding: true,
					Grammar: true, GrammarBNF: `<start> ::= "ok"`}
				cfg.Mutations.StateMachine = category.ID == "seq" && op.Name == "state_explore"
				data, err := json.Marshal(map[string]any{category.OperatorsField: []string{op.Name}})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &cfg.Mutations); err != nil {
					t.Fatal(err)
				}
				if err := ValidateCampaignConfig(&cfg); err != nil {
					t.Fatal("advertised operator cannot be selected", err)
				}
			})
		}
	}
}

// Restricted operators must fail before resource admission and traffic generation.
func TestCampaignRejectsMissingOperatorPrerequisites(t *testing.T) {
	for _, mutations := range []model.MutationConfig{
		{JSONBody: true, JSON: []string{"invalid_number"}},
		{Headers: true, Header: []string{"conflicting"}},
		{MultipartBody: true, Multipart: []string{"boundary_mismatch"}},
		{MultipartBody: true, Multipart: []string{"content_disposition_injection"}},
		{Encoding: true, EncodingOps: []string{"mixed_utf8_utf16"}},
		{Encoding: true, EncodingOps: []string{"overlong_utf8"}},
		{Encoding: true, EncodingOps: []string{"null_raw"}},
		{Encoding: true, EncodingOps: []string{"null_utf16"}},
		{Grammar: true, GrammarOps: []string{"custom"}},
		{Sequence: true, Seq: []string{"drop_setup"}},
		{Sequence: true, DependencyInference: true, Seq: []string{"state_explore"}},
	} {
		cfg := operatorContractConfig()
		cfg.Mutations = mutations
		if err := ValidateCampaignConfig(&cfg); err == nil {
			t.Fatal("operator requirements were deferred until execution", mutations)
		}
	}
}

func operatorContractConfig() model.CampaignConfig {
	return model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://target.invalid"},
		Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
}
