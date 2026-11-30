package mutate

import (
	"context"
	"encoding/json"
	"math/rand"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
)

// Restoring rebinds offsets to the old corpus and makes no generator request.
func TestLLMPlanSnapshotRestoresExactEditsAndRejectsSubstitution(t *testing.T) {
	seed := llmSeed(`{"email":"original@example.invalid"}`)
	cfg := model.LLMMutationConfig{Enabled: true}
	builder := llmBuilder(t, seed, cfg)
	plan, err := builder.Prepare(context.Background(), payloadGeneratorFunc(func(_ context.Context, req LLMPayloadRequest) (LLMPayloadBatch, error) {
		return LLMPayloadBatch{Model: "fixture/local", Payloads: []LLMPayload{{TargetID: req.Targets[0].ID, Value: "saved@example.invalid"}}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	pipeline := NewPipeline(model.MutationConfig{}, PipelineResources{})
	pipeline.SetLLMPlan(plan)
	data, err := pipeline.LLMPlanSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := llmBuilder(t, seed, cfg).Restore(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Mutate(seed, rand.New(rand.NewSource(123)), 1), restored.Mutate(seed, rand.New(rand.NewSource(123)), 1)) {
		t.Fatal("restored plan changed mutation")
	}
	if _, err = llmBuilder(t, llmSeed(`{"email":"changed@example.invalid"}`), cfg).Restore(data); err == nil {
		t.Fatal("plan accepted a different corpus")
	}
	var stored savedLLMPlan
	if err = json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	stored.Batch.Payloads[0].Value = "substituted@example.invalid"
	changed, _ := json.Marshal(stored)
	if _, err = llmBuilder(t, seed, cfg).Restore(changed); err == nil {
		t.Fatal("plan digest substitution accepted")
	}
	stored.Prompt = "future-format"
	changed, _ = json.Marshal(stored)
	if _, err = llmBuilder(t, seed, cfg).Restore(changed); err == nil {
		t.Fatal("unknown plan version accepted")
	}
	data[0] = '!'
	if _, err = pipeline.LLMPlanSnapshot(); err != nil {
		t.Fatal("caller mutated owned plan", err)
	}
}

// A plan for /path cannot silently bind to the distinct /path? request.
func TestLLMPlanSnapshotSeparatesEmptyQueryMarker(t *testing.T) {
	seed := llmSeed(`{"email":"original@example.invalid"}`)
	cfg := model.LLMMutationConfig{Enabled: true}
	plan, err := llmBuilder(t, seed, cfg).Prepare(context.Background(), payloadGeneratorFunc(func(_ context.Context, req LLMPayloadRequest) (LLMPayloadBatch, error) {
		return LLMPayloadBatch{Model: "fixture/local", Payloads: []LLMPayload{{TargetID: req.Targets[0].ID, Value: "saved@example.invalid"}}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	pipeline := NewPipeline(model.MutationConfig{}, PipelineResources{})
	pipeline.SetLLMPlan(plan)
	snapshot, err := pipeline.LLMPlanSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	seed.Request.ForceQuery = true
	if got := plan.Mutate(seed, rand.New(rand.NewSource(1)), 1); got.Status == MutationApplied {
		t.Fatal("plan targeted a different request URI")
	}
	if _, err := llmBuilder(t, seed, cfg).Restore(snapshot); err == nil {
		t.Fatal("snapshot accepted a different request URI")
	}
}
