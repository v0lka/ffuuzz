package mutate

import (
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Direct callers receive the same request evidence as pipeline consumers.
func TestStructuredMutationEvidenceAtBoundary(t *testing.T) {
	raw := protocolExchange("application/graphql", `{ user { name } }`)
	raw.Request.Headers["Content-Length"] = []string{"19"}
	get := protocolExchange("text/plain", "")
	get.Request.Method = "GET"
	get.Request.Query = "query=%7Buser%7Bname%7D%7D"
	header := protocolExchange("text/plain", "")
	header.Request.Headers["From"] = []string{"before@example.invalid"}
	probes := []wireProbe{
		{"graphql/raw", raw, &GraphQLMutator{EnabledOps: []string{"field_injection"}}},
		{"graphql/get", get, &GraphQLMutator{EnabledOps: []string{"field_injection"}}},
		{"grammar/header", header, &GrammarAwareStringMutator{EnabledOps: []string{"email"}}},
	}
	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			result := probe.m.Mutate(probe.ex, newRNG(7), 1)
			assertMutationEvidence(t, probe.ex, result)
			if result.Status != MutationApplied {
				t.Fatalf("expected complete applied result: %+v", result)
			}
			assertReproducible(t, probe.m, probe.ex)
		})
	}
}

// Unsupported inputs and disabled operators carry their own explicit outcome.
func TestStructuredMutationSkippedContract(t *testing.T) {
	ex := protocolExchange("text/plain", "unstructured")
	probes := []wireProbe{
		{"graphql/disabled", ex, &GraphQLMutator{EnabledOps: []string{}}},
		{"graphql/unsupported", ex, &GraphQLMutator{}},
		{"grammar/disabled", ex, &GrammarAwareStringMutator{EnabledOps: []string{}}},
		{"grammar/unsupported", ex, &GrammarAwareStringMutator{EnabledOps: []string{"json_value"}}},
	}
	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			result := probe.m.Mutate(probe.ex, newRNG(7), 1)
			assertMutationEvidence(t, probe.ex, result)
			if result.Status != MutationSkipped || len(result.Changes) != 0 {
				t.Fatalf("incomplete skipped result: %+v", result)
			}
			assertMutationEvidence(t, probe.ex, probe.m.Mutate(probe.ex, nil, 1))
			assertReproducible(t, probe.m, probe.ex)
		})
	}
}

// A completed result does not bypass the pipeline's configured request limits.
func TestStructuredMutationPipelineBudget(t *testing.T) {
	ex := protocolExchange("application/json", `{"query":"{ user { name } }","value":"before"}`)
	ex.Request.Headers["X-Large"] = []string{strings.Repeat("x", 128)}
	for _, cfg := range []model.MutationConfig{
		{GraphQL: true, GraphQLOps: []string{"field_injection"}, MaxHdrLen: 64},
		{Grammar: true, GrammarOps: []string{"json_document"}, MaxHdrLen: 64},
	} {
		result := NewPipeline(cfg, PipelineResources{}).Mutate(ex, newRNG(1), 1)
		assertMutationEvidence(t, ex, result)
		if result.Status != MutationSkipped || result.Reason != "pipeline_budget_exceeded" {
			t.Fatalf("combined limits lost: %+v", result)
		}
	}
}

// Presence and JSON pointer escaping retain their original evidence semantics.
func TestHeaderDifferenceEvidence(t *testing.T) {
	before := map[string][]string{"X-Nil": nil, "X-Empty": {}, "X-Same": {"keep"}, "X~/Probe": {"old"}}
	after := map[string][]string{"X-Added": nil, "X-Empty": nil, "X-Same": {"keep"}, "X~/Probe": {"new"}}
	changes := changedHeaders(before, after)
	var names []string
	for _, change := range changes {
		names = append(names, change.name)
	}
	if !reflect.DeepEqual(names, []string{"X-Added", "X-Empty", "X-Nil", "X~/Probe"}) {
		t.Fatalf("header differences changed: %v", names)
	}
	beforeEx := model.Exchange{Request: model.RequestData{Headers: before}}
	afterEx := model.Exchange{Request: model.RequestData{Headers: after}}
	for _, change := range changes {
		evidence := change.evidence("header", "add", "semantic")
		if recordedField(beforeEx, evidence.Locator) != evidence.OldValue || recordedField(afterEx, evidence.Locator) != evidence.NewValue {
			t.Fatalf("header value or pointer lost: %+v", evidence)
		}
	}
}
