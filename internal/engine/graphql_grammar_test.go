package engine

import (
	"encoding/base64"
	"encoding/json"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"math/rand"
	"strings"
	"testing"
)

func TestCampaignGraphQLAndGrammarWiring(t *testing.T) {
	for _, tc := range []struct{ name, settings, body, want string }{
		{"graphql", `{"graphql":true,"graphql_operators":["introspection"]}`, `{"query":"{ user { name } }","extensions":{"keep":true}}`, "graphql:introspection"},
		{"grammar", `{"grammar":true,"grammar_operators":["custom"],"grammar_bnf":"<entry> ::= \"training-marker\"","grammar_start":"entry"}`, `{"value":"original","n":9007199254740993}`, "grammar:custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg model.MutationConfig
			if err := json.Unmarshal([]byte(tc.settings), &cfg); err != nil {
				t.Fatal(err)
			}
			ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/graphql", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(tc.body))}}
			result := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
			if result.Status != mutate.MutationApplied || len(result.Operators) != 1 || result.Operators[0] != tc.want {
				t.Fatalf("campaign configuration lost: %+v", result)
			}
			body, _ := base64.StdEncoding.DecodeString(result.Exchange.Request.BodyB64)
			if !json.Valid(body) {
				t.Fatal("broken outer JSON")
			}
			if tc.name == "grammar" && (!strings.Contains(string(body), "training-marker") || !strings.Contains(string(body), "9007199254740993")) {
				t.Fatal("custom grammar/start or number changed", string(body))
			}
			cfg.MaxBodyLen = 1
			if got := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1); got.Status == mutate.MutationApplied {
				t.Fatal("campaign body limit ignored")
			}
		})
	}
}

func TestCampaignGraphQLBudgetsReachMutator(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/graphql", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"query":"{ user { name } }"}`))}}
	cfg := model.MutationConfig{GraphQL: true, GraphQLOps: []string{"batch"}, GraphQLMaxBatch: 2}
	result := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	body, _ := base64.StdEncoding.DecodeString(result.Exchange.Request.BodyB64)
	var batch []json.RawMessage
	if err := json.Unmarshal(body, &batch); err != nil || len(batch) != 2 {
		t.Fatal("batch limit not wired", string(body), err)
	}
	cfg.GraphQLOps = []string{"depth_bomb"}
	cfg.GraphQLMaxDepth = 2
	result = newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	body, _ = base64.StdEncoding.DecodeString(result.Exchange.Request.BodyB64)
	var envelope struct{ Query string }
	if json.Unmarshal(body, &envelope) != nil || strings.Count(strings.Join(strings.Fields(envelope.Query), " "), "user {") != 3 {
		t.Fatal("depth limit not wired", string(body))
	}
	cfg.GraphQLOps = []string{"alias_abuse"}
	cfg.GraphQLMaxAliases = 2
	result = newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	body, _ = base64.StdEncoding.DecodeString(result.Exchange.Request.BodyB64)
	if json.Unmarshal(body, &envelope) != nil || strings.Count(envelope.Query, ": user") != 2 {
		t.Fatal("alias limit not wired", string(body))
	}
}
