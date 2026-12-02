package operations

import (
	"ffuuzz/internal/model"
	"testing"
)

func TestGraphQLAndGrammarValidation(t *testing.T) {
	base := model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://example.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
	for _, m := range []model.MutationConfig{
		{GraphQL: true, GraphQLMaxDepth: 65}, {GraphQL: true, GraphQLMaxAliases: 65}, {GraphQL: true, GraphQLMaxBatch: 17},
		{GraphQL: true, GraphQLOps: []string{"typo"}}, {Grammar: true, GrammarOps: []string{"typo"}},
		{Grammar: true, GrammarOps: []string{"custom"}}, {Grammar: true, GrammarBNF: `<start> ::= <missing>`},
		{Grammar: true, GrammarBNF: `<start> ::= <start>`}, {Grammar: true, GrammarBNF: `<other> ::= "ok"`},
	} {
		c := base
		c.Mutations = m
		if err := ValidateCampaignConfig(&c); err == nil {
			t.Fatalf("invalid mutation config accepted: %+v", m)
		}
	}
	base.Mutations = model.MutationConfig{Grammar: true, GrammarOps: []string{"custom"}, GrammarBNF: `<entry> ::= "ok" | <entry>`, GrammarStart: "entry"}
	if err := ValidateCampaignConfig(&base); err != nil {
		t.Fatal("productive recursive grammar rejected", err)
	}
}
