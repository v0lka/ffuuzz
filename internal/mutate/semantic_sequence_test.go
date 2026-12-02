package mutate

import (
	"context"
	"encoding/base64"
	"net/http"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

func semanticSequenceFixture(t *testing.T) []model.Exchange {
	t.Helper()
	exs := []model.Exchange{
		{RequestID: "same-id", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "same-id", Request: model.RequestData{Method: "GET", Path: "/users/42"}},
		{RequestID: "same-id", Request: model.RequestData{Method: "DELETE", Path: "/users/42"}},
		{RequestID: "same-id", Request: model.RequestData{Method: "GET", Path: "/health"}},
	}
	prepared, _, err := stateful.Prepare(context.Background(), exs, "semantic-fixture")
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

// Generation preserves payloads, emits exact traces, and owns all replay metadata.
func TestSemanticSequenceContract(t *testing.T) {
	for _, op := range SemanticSeqOps {
		t.Run(op, func(t *testing.T) {
			exs := semanticSequenceFixture(t)
			original := copyExchanges(exs)
			m := &SeqMutator{EnabledOps: []string{op}, DependencyInference: true, MaxExchanges: 8}
			applied := 0
			for seed := int64(0); seed < 40; seed++ {
				r := m.Mutate(exs, newRNG(seed), 1)
				if !reflect.DeepEqual(r, m.Mutate(exs, newRNG(seed), 1)) || !reflect.DeepEqual(exs, original) {
					t.Fatal("nondeterministic generation or shared input")
				}
				if r.Status == MutationNoOp && op == "dependency_preserving" {
					continue
				}
				if r.Status != MutationApplied || r.Sequence == nil || len(r.Changes) != 1 || len(r.Operators) != 1 || r.Operators[0] != "seq:"+op || len(r.Exchanges) > 8 {
					t.Fatalf("operator contract: %+v", r)
				}
				applied++
				for idx, originalIdx := range r.Sequence.Order {
					if !reflect.DeepEqual(exs[originalIdx].Request, r.Exchanges[idx].Request) {
						t.Fatal("sequence operation changed request bytes")
					}
					proof := *r.Sequence
					proof.ControlIndex = originalIdx
					_, err := stateful.ValidateSequencePair(exs, r.Exchanges, idx, &proof)
					if (err == nil) != stateful.SequenceTargetChanged(proof.Order, idx) {
						t.Fatal("proof accepted an unchanged prefix or rejected an actual mutation", err)
					}
				}
				r.Exchanges[0].ReplayState.Step = "changed-output"
				if !reflect.DeepEqual(exs, original) {
					t.Fatal("sequence metadata aliases the corpus")
				}
			}
			if applied == 0 {
				t.Fatal("operator never emitted an applied candidate")
			}
		})
	}
}

// A missing setup opt-in is attached only to dependencies unavailable in that prefix.
func TestSemanticSequenceMissingBindingAndBudgets(t *testing.T) {
	exs := semanticSequenceFixture(t)
	for _, op := range SemanticSeqOps {
		if r := (&SeqMutator{EnabledOps: []string{op}}).Mutate(exs, newRNG(1), 1); r.Status != MutationSkipped || r.Reason != "dependency_inference_required" {
			t.Fatal("semantic operation bypassed inference opt-in")
		}
	}
	r := (&SeqMutator{EnabledOps: []string{"drop_setup"}, DependencyInference: true}).Mutate(exs, newRNG(1), 1)
	if r.Exchanges[0].ReplayState.Bindings[0].AllowMissing != true {
		t.Fatal("deliberate missing dependency remains blocked")
	}
	runtime, _ := stateful.NewRuntime(r.Exchanges)
	if err := runtime.Apply(&r.Exchanges[0]); err != nil {
		t.Fatal("missing setup could not be probed", err)
	}
	runtime.Capture(exs[0].ReplayState.Step, model.ResponseData{Status: 500})
	if err := runtime.Apply(&r.Exchanges[0]); err == nil {
		t.Fatal("failed setup was treated as deliberately absent")
	}
	if r := (&SeqMutator{EnabledOps: []string{"replay_cleanup"}, DependencyInference: true, MaxExchanges: len(exs)}).Mutate(exs, newRNG(1), 1); r.Status != MutationSkipped || len(r.Operators) != 0 {
		t.Fatal("duplicate cleanup exceeded step limit")
	}
	bare, _, _ := stateful.Prepare(context.Background(), []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}, "bare")
	if r := (&SeqMutator{EnabledOps: []string{"drop_setup"}, DependencyInference: true}).Mutate(bare, newRNG(1), 1); r.Status != MutationSkipped || len(r.Changes) != 0 {
		t.Fatal("unrelated request became a dependency mutation")
	}
}

// Proofs reject arbitrary edits, wrong occurrence mappings and fabricated fallback flags.
func TestSemanticSequenceProofRejectsTampering(t *testing.T) {
	for _, kind := range []string{"wire", "step", "mapping", "order", "fallback", "missing_proof"} {
		t.Run(kind, func(t *testing.T) {
			exs := semanticSequenceFixture(t)
			r := (&SeqMutator{EnabledOps: []string{"replay_cleanup"}, DependencyInference: true}).Mutate(exs, newRNG(1), 1)
			proof := r.Sequence
			proof.ControlIndex = 2
			switch kind {
			case "wire":
				r.Exchanges[3].Request.Query = "unrelated=mutation"
			case "step":
				r.Exchanges[3].ReplayState.Step = "different-occurrence"
			case "mapping":
				proof.ControlIndex = 1
			case "order":
				proof.Order[0], proof.Order[1] = proof.Order[1], proof.Order[0]
			case "fallback":
				r.Exchanges[3].ReplayState.Bindings[0].AllowMissing = true
			case "missing_proof":
				proof = nil
			}
			if _, err := stateful.ValidateSequencePair(exs, r.Exchanges, 3, proof); err == nil {
				t.Fatal("tampered sequence proof accepted")
			}
		})
	}
}

// Deletion without creation retains authentication setup and excludes token-only links.
func TestSemanticCleanupRetainsAuthentication(t *testing.T) {
	entries := []model.Exchange{
		{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/login"}, Response: model.ResponseData{Status: 200, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"access_token":"recorded-token"}`))}},
		{RequestID: "create", Request: model.RequestData{Method: "POST", Path: "/users", Headers: http.Header{"Authorization": {"Bearer recorded-token"}}}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "delete", Request: model.RequestData{Method: "DELETE", Path: "/users/42", Headers: http.Header{"Authorization": {"Bearer recorded-token"}}}},
	}
	prepared, _, _ := stateful.Prepare(context.Background(), entries, "authenticated")
	r := (&SeqMutator{EnabledOps: []string{"cleanup_without_creation"}, DependencyInference: true}).Mutate(prepared, newRNG(1), 1)
	if r.Status != MutationApplied || !reflect.DeepEqual(r.Sequence.Order, []int{0, 2}) {
		t.Fatal("cleanup removed login rather than resource creation")
	}
	for _, b := range r.Exchanges[1].ReplayState.Bindings {
		if b.Target.Location == "header" && b.AllowMissing || b.Target.Location == "path" && !b.AllowMissing {
			t.Fatal("fallback policy conflates authentication with resource identity")
		}
	}
}
