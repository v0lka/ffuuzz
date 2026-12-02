package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"github.com/rs/zerolog"
)

type enginePayloadFunc func(context.Context, mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error)

func (f enginePayloadFunc) GeneratePayloads(ctx context.Context, req mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
	return f(ctx, req)
}

type llmRecordings struct{}

func (llmRecordings) GetByID(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
	return &model.RecordingSession{ID: id, Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/json", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"email":"PRIVATE_VALUE"}`))}, Response: model.ResponseData{Status: 200}}}}, nil
}

func TestCampaignLLMPreparationBeforeTrafficAndNamedBackend(t *testing.T) {
	var prepared atomic.Bool
	var calls, traffic atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traffic.Add(1)
		if !prepared.Load() {
			t.Error("target traffic preceded LLM preparation")
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "generated@example.invalid") {
			t.Errorf("prepared value not applied: %s", body)
		}
		w.WriteHeader(200)
	}))
	defer target.Close()
	c := model.Campaign{ID: "llm-campaign", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{LLMBackend: "local", Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 2, RPS: 100, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Intensity: 1, LLM: model.LLMMutationConfig{Enabled: true}}}}
	cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(llmRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop(), WithLLMBackendResolver(func(id string) (mutate.PayloadGenerator, error) {
		if id != "local" {
			t.Errorf("wrong backend %q", id)
		}
		return enginePayloadFunc(func(_ context.Context, req mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
			calls.Add(1)
			prepared.Store(true)
			return mutate.LLMPayloadBatch{Model: "fixture/local", Payloads: []mutate.LLMPayload{{TargetID: req.Targets[0].ID, Value: "generated@example.invalid"}}}, nil
		}), nil
	}))
	if err := e.StartCampaign(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() { e.campaignWG.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		_ = e.StopAll(context.Background())
		t.Fatal("campaign did not complete")
	}
	if calls.Load() != 1 || traffic.Load() != 2 {
		t.Fatal("wrong preparation/replay counts", calls.Load(), traffic.Load())
	}
}

func TestCampaignLLMStartupCancellationReleasesResources(t *testing.T) {
	c := model.Campaign{ID: "cancel-llm", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Mutations: model.MutationConfig{LLM: model.LLMMutationConfig{Enabled: true}}}}
	cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
	entered := make(chan struct{})
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(llmRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop(), fixtureLLMBackend(enginePayloadFunc(func(ctx context.Context, _ mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
		close(entered)
		<-ctx.Done()
		return mutate.LLMPayloadBatch{}, ctx.Err()
	})))
	result := make(chan error, 1)
	go func() { result <- e.StartCampaign(context.Background(), &c) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("provider was not entered")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := e.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stored, _ := cs.GetByID(ctx, c.ID)
	if stored.Status != model.CampaignStopped || e.resources.workers != 0 || e.IsRunning(c.ID) || len(e.payloadPreparation) != 0 {
		t.Fatal("startup leaked resources", stored.Status)
	}
}

func TestLLMPreparationGateCancellationAndResolverFailure(t *testing.T) {
	b, err := mutate.NewLLMPlanBuilder(model.LLMMutationConfig{Enabled: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := NewEngine(nil, nil, nil, nil, "", zerolog.Nop(), fixtureLLMBackend(enginePayloadFunc(func(context.Context, mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
		calls++
		return mutate.LLMPayloadBatch{}, nil
	})))
	e.payloadPreparation <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.prepareLLMMutations(ctx, b, mutate.NewPipeline(model.MutationConfig{}, mutate.PipelineResources{}), ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-e.payloadPreparation
	if calls != 0 {
		t.Fatal("cancelled queue invoked provider")
	}
	e.payloadResolver = func(string) (mutate.PayloadGenerator, error) { return nil, errors.New("PRIVATE_PROVIDER_URL_AND_KEY") }
	if err := e.prepareLLMMutations(context.Background(), b, mutate.NewPipeline(model.MutationConfig{}, mutate.PipelineResources{}), "unknown"); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(err)
	}
}

// Test providers use the same resolver path as production campaigns.
func fixtureLLMBackend(generator mutate.PayloadGenerator) EngineOption {
	return WithLLMBackendResolver(func(string) (mutate.PayloadGenerator, error) { return generator, nil })
}
