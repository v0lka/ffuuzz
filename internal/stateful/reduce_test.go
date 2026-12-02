package stateful

import (
	"context"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
)

// Every semantic operator keeps its exact wire data and remaps recorded indices.
func TestReduceSequenceOperatorsAndDependencies(t *testing.T) {
	control := explorerFixture(t, "reduction")
	health := model.Exchange{RequestID: "health", Request: model.RequestData{Method: "GET", Path: "/health"}, ReplayState: &model.ReplayState{Step: "health"}}
	control = append(control[:1], append([]model.Exchange{health}, control[1:]...)...)
	for _, tc := range []struct {
		op     string
		order  []int
		target int
	}{
		{"drop_setup", []int{1, 2, 3}, 1},
		{"consumer_before_producer", []int{2, 0, 1, 3}, 0},
		{"cleanup_without_creation", []int{1, 3}, 1},
		{"replay_cleanup", []int{0, 1, 2, 3, 3}, 4},
	} {
		t.Run(tc.op, func(t *testing.T) {
			consumer := 2
			if tc.op == "replay_cleanup" || tc.op == "cleanup_without_creation" {
				consumer = 3
			}
			p := &model.SequenceCriterion{Operator: tc.op, Producer: 0, Consumer: consumer, ControlIndex: tc.order[tc.target], Order: tc.order}
			candidate, err := BuildSequence(control, *p)
			if err != nil {
				t.Fatal(err)
			}
			c, s, idx, proof, kept, err := ReduceSequence(control, candidate, tc.target, p, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ValidateSequencePair(c, s, idx, proof); err != nil {
				t.Fatal(err)
			}
			for i, old := range kept {
				if !reflect.DeepEqual(candidate[old].Request, s[i].Request) {
					t.Fatal("wire edit during sequence reduction")
				}
			}
			// A used producer and either semantic endpoint are never deletable.
			if _, _, _, _, _, err := ReduceSequence(control, candidate, tc.target, p, 0); err == nil {
				t.Fatal("semantic producer removed")
			}
		})
	}
	// Removing the only reordered independent action must not erase the mutation itself.
	p := &model.SequenceCriterion{Operator: "dependency_preserving", Producer: 0, Consumer: 2, ControlIndex: 3, Order: []int{1, 0, 2, 3}}
	candidate, err := BuildSequence(control, *p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := ReduceSequence(control, candidate, 3, p, 1); err == nil {
		t.Fatal("reduction erased the changed preparation")
	}
}

func TestReduceExplorationRebuildsAbstractIdentity(t *testing.T) {
	control := explorerFixture(t, "exploration-reduction")
	control = append(control, model.Exchange{RequestID: "unused", Request: model.RequestData{Method: "GET", Path: "/health"}, Response: model.ResponseData{Status: 204}, ReplayState: &model.ReplayState{Step: "unused"}})
	e, err := NewExplorer(model.StateMachineLimits{MaxDepth: 5}, 1)
	if err != nil {
		t.Fatal(err)
	}
	probe, _, err := e.Next(context.Background(), control, 5)
	if err != nil || probe == nil {
		t.Fatal(err)
	}
	for probe.Criterion.Consumer == 3 {
		probe.Observe(successfulProbe(probe, control))
		probe.Close()
		probe, _, err = e.Next(context.Background(), control, 5)
		if err != nil || probe == nil {
			t.Fatal("missing non-health exploration action", err)
		}
	}
	defer probe.Close()
	proof := probe.Criterion
	proof.ControlIndex = proof.Consumer
	candidate, err := BuildSequence(control, *proof)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := ReduceSequence(control, candidate, len(candidate)-1, proof, 3); err != nil {
		t.Fatal("unrelated recorded action could not be removed", err)
	}
}
