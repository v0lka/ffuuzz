package mutate

import (
	"math/rand"
	"testing"

	"ffuuzz/internal/model"
)

func TestCombinedURIAndLLMMutationsUseOriginalPlan(t *testing.T) {
	ex := llmSeed(`{"s":"a"}`)
	b := llmBuilder(t, ex, model.LLMMutationConfig{Enabled: true})
	plan, err := b.freeze(LLMPayloadBatch{Model: "fixture", Payloads: []LLMPayload{{"t1", "boundary"}}})
	if err != nil {
		t.Fatal(err)
	}
	p := NewPipeline(model.MutationConfig{Intensity: 1, PathQuery: true, URI: []string{"query_param"}, CombineMutations: true}, PipelineResources{})
	p.SetLLMPlan(plan)
	for seed := int64(0); seed < 20; seed++ {
		result := p.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
		llm, uri := false, false
		for _, operator := range result.Operators {
			if operator == "llm:json_string" {
				llm = true
			} else {
				uri = true
			}
		}
		if !llm || !uri || result.Status != MutationApplied {
			t.Fatalf("seed %d lost a combined mutation: %+v", seed, result)
		}
	}
}
