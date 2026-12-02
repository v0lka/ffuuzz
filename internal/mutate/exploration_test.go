package mutate

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

// Exploration uses explicit frontier state; the artifact, rather than seed alone, records it.
func TestStateExploreContract(t *testing.T) {
	entries := semanticSequenceFixture(t)
	entries[1].Response.Status = 200
	entries[2].Response.Status = 204
	entries[3].Response.Status = 200
	e, err := stateful.NewExplorer(model.StateMachineLimits{MaxDepth: 2}, 1)
	if err != nil {
		t.Fatal(err)
	}
	m := &SeqMutator{DependencyInference: true, Explorer: e, MaxExchanges: 2}
	r := m.MutateContext(context.Background(), entries, newRNG(1), 1)
	if r.Status != MutationApplied || !r.ExplorationSelected || r.Exploration == nil || len(r.Operators) != 1 || r.Operators[0] != "seq:state_explore" || len(r.Exchanges) > 2 || len(r.Changes) != 1 {
		t.Fatalf("exploration contract failed: %+v", r)
	}
	defer r.Exploration.Close()
	if _, err := stateful.ValidateSequencePair(entries, r.Exchanges, len(r.Exchanges)-1, r.Sequence); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []*SeqMutator{{EnabledOps: []string{"state_explore"}}, {EnabledOps: []string{"state_explore"}, DependencyInference: true}} {
		r := missing.Mutate(entries, newRNG(1), 1)
		if r.Status != MutationSkipped || !r.ExplorationSelected || r.Exploration != nil {
			t.Fatal("exploration bypassed its configuration")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := m.MutateContext(ctx, entries, newRNG(1), 1); r.Status != MutationSkipped || r.Reason != "cancelled" {
		t.Fatal("cancelled model scheduled work")
	}
}
