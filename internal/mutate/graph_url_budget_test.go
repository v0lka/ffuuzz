package mutate

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// URL mutators and the pipeline share the configured request-target budget.
func TestGraphQLGETUsesEffectiveURLBudget(t *testing.T) {
	ex := protocolExchange("application/json", "")
	ex.Request.Method, ex.Request.Path = "GET", "/graphql"
	ex.Request.Query = "query=" + url.QueryEscape("{ user { id } }") + "&padding=" + strings.Repeat("x", 8300)
	mutator := &GraphQLMutator{MaxURLLen: 12000, EnabledOps: []string{"field_injection"}}
	result := mutator.Mutate(ex, newRNG(7), 1)
	if result.Status != MutationApplied || result.Exchange.Request.RequestTargetLength() <= model.DefaultHTTPURLBytes || result.Exchange.Request.RequestTargetLength() > mutator.MaxURLLen {
		t.Fatal("configured larger URL budget was ignored", result.Status, result.Reason)
	}
	assertMutationEvidence(t, ex, result)
	if !strings.HasSuffix(result.Exchange.Request.Query, "&padding="+strings.Repeat("x", 8300)) {
		t.Fatal("URL budget handling changed an unrelated parameter")
	}
	boundary := result.Exchange.Request.RequestTargetLength()
	for _, limit := range []int{0, boundary - 1, boundary} {
		mutator.MaxURLLen = limit
		got := mutator.Mutate(ex, newRNG(7), 1)
		if limit == boundary {
			if got.Status != MutationApplied {
				t.Fatal("exact URL boundary was rejected", got.Reason)
			}
		} else if got.Status != MutationSkipped || got.Reason != "url_budget_exceeded" || !reflect.DeepEqual(got.Exchange, ex) {
			t.Fatal("rejected URL candidate changed the input", got.Status, got.Reason)
		}
	}
	for _, limit := range []int{0, 12000} {
		pipeline := NewPipeline(model.MutationConfig{GraphQL: true, GraphQLOps: []string{"field_injection"}, MaxURLLen: limit}, PipelineResources{})
		got := pipeline.Mutate(ex, newRNG(7), 1)
		if limit == 12000 && got.Status != MutationApplied || limit == 0 && got.Status != MutationSkipped {
			t.Fatal("pipeline and GraphQL URL limits differ", limit, got.Status, got.Reason)
		}
		assertMutationEvidence(t, ex, got)
	}
}
