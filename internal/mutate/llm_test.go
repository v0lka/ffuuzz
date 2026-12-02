package mutate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/model"
)

type payloadGeneratorFunc func(context.Context, LLMPayloadRequest) (LLMPayloadBatch, error)

func (f payloadGeneratorFunc) GeneratePayloads(ctx context.Context, req LLMPayloadRequest) (LLMPayloadBatch, error) {
	return f(ctx, req)
}

func llmSeed(body string) model.Exchange {
	return model.Exchange{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_ENDPOINT", Query: "PRIVATE_QUERY", Headers: map[string][]string{"Content-Type": {"application/json"}, "Authorization": {"Bearer PRIVATE_TOKEN"}, "Content-Length": {"999"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}
}

func llmBuilder(t *testing.T, ex model.Exchange, cfg model.LLMMutationConfig) *LLMPlanBuilder {
	t.Helper()
	b, err := NewLLMPlanBuilder(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	b.Observe(model.RecordingSession{Entries: []model.Exchange{ex}})
	return b
}

func TestLLMPlanRedactsInputAndBoundsRetainedTargets(t *testing.T) {
	ex := llmSeed(`{"PRIVATE_KEY":"PRIVATE_VALUE","password":"PRIVATE_PASSWORD","email":"PRIVATE_EMAIL","items":["PRIVATE_ITEM",1,true]}`)
	b := llmBuilder(t, ex, model.LLMMutationConfig{Enabled: true, MaxTargets: 3})
	for i := 0; i < 50; i++ {
		b.Observe(model.RecordingSession{Entries: []model.Exchange{ex}})
	}
	req := b.Request()
	if len(req.Targets) != 3 || len(b.seen) != 3 || req.Targets[1].Semantic != "credential" || req.Targets[2].Semantic != "email" {
		t.Fatal(req, len(b.seen))
	}
	raw, _ := json.Marshal(req)
	for _, private := range []string{"PRIVATE", "password", "Authorization", "Bearer"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("private source text in prompt: %s", raw)
		}
	}
	if err := ValidateLLMPayloadRequest(req); err != nil {
		t.Fatal(err)
	}
	req.Targets[0].Semantic = "PRIVATE_INSTRUCTION"
	if b.Request().Targets[0].Semantic == req.Targets[0].Semantic {
		t.Fatal("request aliases builder")
	}
	if ValidateLLMPayloadRequest(req) == nil {
		t.Fatal("arbitrary metadata accepted")
	}
}

func TestLLMPlanPreparesOnceAndReplaysDeterministically(t *testing.T) {
	ex := llmSeed(" {\"email\": \"PRIVATE_EMAIL\", \"untouched\":9007199254740993} ")
	original := model.CloneExchange(ex)
	b := llmBuilder(t, ex, model.LLMMutationConfig{Enabled: true})
	calls := 0
	m, err := b.Prepare(context.Background(), payloadGeneratorFunc(func(_ context.Context, req LLMPayloadRequest) (LLMPayloadBatch, error) {
		calls++
		return LLMPayloadBatch{Model: "fixture/model", Payloads: []LLMPayload{{req.Targets[0].ID, "' OR 1=1 --"}, {req.Targets[0].ID, "synthetic@example.invalid"}}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	first := m.Mutate(ex, rand.New(rand.NewSource(7)), 1)
	second := m.Mutate(ex, rand.New(rand.NewSource(7)), 1)
	if first.Status != MutationApplied || !reflect.DeepEqual(first, second) || calls != 1 {
		t.Fatal(first, second, calls)
	}
	if !reflect.DeepEqual(ex, original) {
		t.Fatal("mutated corpus seed")
	}
	body, _ := base64.StdEncoding.DecodeString(first.Exchange.Request.BodyB64)
	if !strings.Contains(string(body), `"untouched":9007199254740993`) || !strings.HasPrefix(string(body), " {") || !json.Valid(body) {
		t.Fatalf("bytes outside target changed: %s", body)
	}
	if _, ok := first.Exchange.Request.Headers["Content-Length"]; ok {
		t.Fatal("stale content length retained")
	}
	if first.Changes[0].LLM == nil || len(first.Changes[0].LLM.PlanSHA256) != 64 || first.Changes[0].LLM.Model != "fixture/model" || first.Changes[0].JSONPointer != "/email" {
		t.Fatal(first.Changes)
	}
	cloned := model.CloneMutationChanges(first.Changes)
	cloned[0].LLM.Model = "changed"
	if first.Changes[0].LLM.Model == "changed" {
		t.Fatal("provenance aliases clone")
	}
	// A different request must not receive this frozen plan.
	wrong := model.CloneExchange(ex)
	wrong.Request.Path = "/other"
	if got := m.Mutate(wrong, rand.New(rand.NewSource(7)), 1); got.Status == MutationApplied {
		t.Fatal("plan rebound to different request")
	}
	// Concurrent workers read the same immutable plan.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if got := m.Mutate(ex, rand.New(rand.NewSource(7)), 1); !reflect.DeepEqual(got, first) {
					t.Error("concurrent plan changed")
				}
			}
		}()
	}
	wg.Wait()
}

func TestLLMPlanRejectsUnusableInputsAndInvalidValues(t *testing.T) {
	for _, body := range []string{`{"n":1}`, `{"same":"a","same":"b"}`, `{broken}`} {
		b := llmBuilder(t, llmSeed(body), model.LLMMutationConfig{Enabled: true})
		if len(b.Request().Targets) > 0 {
			t.Fatalf("unsupported input accepted: %s", body)
		}
		if _, err := b.Prepare(context.Background(), payloadGeneratorFunc(func(context.Context, LLMPayloadRequest) (LLMPayloadBatch, error) {
			t.Error("provider called for unsupported input")
			return LLMPayloadBatch{}, nil
		})); err == nil {
			t.Fatal("missing failure")
		}
	}
	b := llmBuilder(t, llmSeed(`{"s":"a"}`), model.LLMMutationConfig{Enabled: true, MaxPayloads: 1})
	for _, batch := range []LLMPayloadBatch{
		{Model: "fixture", Payloads: nil},
		{Model: "fixture", Payloads: []LLMPayload{{"unknown", "x"}}},
		{Model: "fixture", Payloads: []LLMPayload{{"t1", strings.Repeat("x", 513)}}},
		{Model: "fixture", Payloads: []LLMPayload{{"t1", "a"}}},
		{Model: "fixture", Payloads: []LLMPayload{{"t1", "x"}, {"t1", "y"}}},
		{Model: "bad\nmodel", Payloads: []LLMPayload{{"t1", "x"}}},
	} {
		if _, err := b.freeze(batch); err == nil {
			t.Fatalf("invalid plan accepted: %#v", batch)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Prepare(ctx, payloadGeneratorFunc(func(ctx context.Context, _ LLMPayloadRequest) (LLMPayloadBatch, error) {
		return LLMPayloadBatch{}, ctx.Err()
	})); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := b.Prepare(context.Background(), nil); err == nil {
		t.Fatal("missing provider accepted")
	}
}

func TestLLMPlanPreservesSafeProviderFailures(t *testing.T) {
	for _, code := range []string{"LLM_INPUT_TOO_LARGE", "LLM_AUTH_FAILED"} {
		b := llmBuilder(t, llmSeed(`{"s":"a"}`), model.LLMMutationConfig{Enabled: true})
		plan, err := b.Prepare(context.Background(), payloadGeneratorFunc(func(context.Context, LLMPayloadRequest) (LLMPayloadBatch, error) {
			return LLMPayloadBatch{}, fmt.Errorf("PRIVATE_PROVIDER_DATA: %w", &model.LLMError{Code: code})
		}))
		var failure *model.LLMError
		if plan != nil || !errors.As(err, &failure) || failure.Code != code || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("safe provider category lost or wrapper exposed", plan, err)
		}
	}
	b := llmBuilder(t, llmSeed(`{"s":"a"}`), model.LLMMutationConfig{Enabled: true})
	_, err := b.Prepare(context.Background(), payloadGeneratorFunc(func(context.Context, LLMPayloadRequest) (LLMPayloadBatch, error) {
		return LLMPayloadBatch{}, errors.New("PRIVATE_UNTYPED_FAILURE")
	}))
	if err == nil || strings.Contains(err.Error(), "PRIVATE_") {
		t.Fatal("arbitrary provider failure was exposed", err)
	}
}

func TestLLMPipelineUsesPlanAndPreservesBudgets(t *testing.T) {
	ex := llmSeed(`{"s":"a"}`)
	b := llmBuilder(t, ex, model.LLMMutationConfig{Enabled: true})
	plan, err := b.freeze(LLMPayloadBatch{Model: "fixture", Payloads: []LLMPayload{{"t1", "boundary"}}})
	if err != nil {
		t.Fatal(err)
	}
	p := NewPipeline(model.MutationConfig{Intensity: 1}, PipelineResources{})
	p.SetLLMPlan(plan)
	if got := p.Mutate(ex, rand.New(rand.NewSource(1)), 1); got.Status != MutationApplied || got.Operators[0] != "llm:json_string" {
		t.Fatal(got)
	}
	// Reuse the prepared plan with a separately resolved, tighter run policy.
	p = NewPipeline(model.MutationConfig{Intensity: 1, MaxBodyLen: 10}, PipelineResources{})
	p.SetLLMPlan(plan)
	if got := p.Mutate(ex, rand.New(rand.NewSource(1)), 1); got.Status == MutationApplied {
		t.Fatal("pipeline body cap bypassed")
	}
}

func TestLLMMutationConfigBounds(t *testing.T) {
	for _, cfg := range []model.LLMMutationConfig{{MaxTargets: 1}, {Enabled: true, MaxTargets: 33}, {Enabled: true, MaxPayloads: -1}, {Enabled: true, TimeoutSec: 301}} {
		if _, err := ResolveLLMMutationConfig(cfg); err == nil {
			t.Fatal(cfg)
		}
	}
	resolved, err := ResolveLLMMutationConfig(model.LLMMutationConfig{Enabled: true})
	if err != nil || resolved.MaxTargets != 8 || resolved.MaxPayloads != 16 || resolved.TimeoutSec != 120 {
		t.Fatal(resolved, err)
	}
}

func FuzzLLMMutator(f *testing.F) {
	f.Add("hello", int64(1))
	f.Add("\"\\\n' OR 1=1", int64(2))
	f.Fuzz(func(t *testing.T, value string, seed int64) {
		if len(value) > MaxLLMValueBytes {
			t.Skip()
		}
		ex := llmSeed(`{"s":"original","n":9007199254740993}`)
		b := llmBuilder(t, ex, model.LLMMutationConfig{Enabled: true})
		m, err := b.freeze(LLMPayloadBatch{Model: "fixture", Payloads: []LLMPayload{{"t1", value}}})
		if err != nil {
			return
		}
		result := m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
		if result.Status != MutationApplied {
			t.Fatal(result)
		}
		body, _ := base64.StdEncoding.DecodeString(result.Exchange.Request.BodyB64)
		if !json.Valid(body) || !strings.Contains(string(body), `"n":9007199254740993`) {
			t.Fatal(string(body))
		}
	})
}
