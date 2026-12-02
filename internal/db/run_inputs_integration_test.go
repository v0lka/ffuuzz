package db

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type retainedPayloadGenerator func(context.Context, mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error)

func (f retainedPayloadGenerator) GeneratePayloads(ctx context.Context, req mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
	return f(ctx, req)
}

// A new engine repeats old HTTP bytes and the old LLM plan after recordings/config changed.
func TestLiveRetainedRunRepeatsAfterRestartWithoutModelOrMutableRecordings(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	var mu sync.Mutex
	var requests []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.URL.RequestURI()+"|"+r.Header.Get("Cookie")+"|"+string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	rs, cs := d.NewRecordingStore(zerolog.Nop()), NewCampaignStore(d.DB, zerolog.Nop())
	recording := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingIndependent, Source: "json", CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: uuid.NewString() + ".saved.invalid", Port: 80, Path: "/old%2Fpath"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "POST", Path: "/old%2Fpath", Headers: map[string][]string{"Content-Type": {"application/json"}, "Cookie": {"session=SYNTHETIC_PRIVATE"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"email":"original@example.invalid"}`))}, Response: model.ResponseData{Status: 200}}}}
	if _, err := rs.Upsert(ctx, recording); err != nil {
		t.Fatal(err)
	}
	c := model.Campaign{ID: uuid.NewString(), Name: "retained inputs", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{recording.ID}, Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}, Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 1000, MaxTests: 2, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Intensity: 1, LLM: model.LLMMutationConfig{Enabled: true}}}}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM findings WHERE campaign_id=$1", c.ID)
		_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", c.ID)
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=$1", recording.ID)
	})
	var modelCalls atomic.Int32
	build := func(withModel bool) *engine.Engine {
		options := []engine.EngineOption{engine.WithRunInputs(cs, model.DefaultStorageLimits()), engine.WithBuildInfo(&model.BuildInfo{Release: "dev", GoVersion: "go1.27.3"})}
		if withModel {
			options = append(options, engine.WithLLMBackendResolver(func(string) (mutate.PayloadGenerator, error) {
				return retainedPayloadGenerator(func(_ context.Context, req mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
					modelCalls.Add(1)
					return mutate.LLMPayloadBatch{Model: "fixture/saved", Payloads: []mutate.LLMPayload{{TargetID: req.Targets[0].ID, Value: "frozen@example.invalid"}}}, nil
				}), nil
			}))
		}
		return engine.NewEngine(cs, d.NewFindingStore(zerolog.Nop()), NewArtifactStore(d.DB, zerolog.Nop()), corpus.NewManager(rs, zerolog.Nop()), t.TempDir(), zerolog.Nop(), options...)
	}
	first := build(true)
	defer func() { _ = first.StopAll(ctx) }()
	if err := first.StartCampaign(ctx, &c); err != nil {
		t.Fatal(err)
	}
	waitRetainedRun(t, cs, c.ID)
	if err := first.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := cs.ListRuns(ctx, c.ID, 50, 0)
	if err != nil || len(runs) != 1 || !runs[0].InputsRetained || runs[0].InputsExpireAt == nil {
		t.Fatal(runs, err)
	}
	original := runs[0]
	retained, readErr := cs.ReadRunInputs(ctx, c.ID, original.ID, model.DefaultStorageLimits(), nil)
	if readErr != nil || retained.Run.Build == nil || retained.Run.Build.GoVersion != "go1.27.3" {
		t.Fatal("retained producer identity lost", retained, readErr)
	}
	mu.Lock()
	oldRequests := append([]string(nil), requests...)
	requests = nil
	mu.Unlock()
	if len(oldRequests) != 2 || !strings.Contains(oldRequests[0], "frozen@example.invalid") {
		t.Fatal(oldRequests)
	}
	// Mutable source deletion and settings changes must not redirect the repeat.
	if _, err = d.DB.Exec(`DELETE FROM campaign_recordings WHERE campaign_id=$1`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, recording.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := cs.GetByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	changed := fresh.Config
	changed.Target.BaseURL = "http://changed.invalid"
	changed.Mutations.LLM.Enabled = false
	data, _ := json.Marshal(changed)
	if _, err = d.DB.Exec(`UPDATE campaigns SET config=$2 WHERE id=$1`, c.ID, data); err != nil {
		t.Fatal(err)
	}
	fresh, err = cs.GetByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	second := build(false) // No model backend and no live recordings exist anymore.
	defer func() { _ = second.StopAll(ctx) }()
	if err = second.RepeatCampaignRun(ctx, fresh, original.ID); err != nil {
		t.Fatal(err)
	}
	waitRetainedRun(t, cs, c.ID)
	if err = second.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err = cs.ListRuns(ctx, c.ID, 50, 0)
	if err != nil || len(runs) != 2 || runs[0].SourceRunID != original.ID || runs[0].Seed != original.Seed || runs[0].CorpusSHA256 != original.CorpusSHA256 {
		t.Fatal(runs, err)
	}
	mu.Lock()
	repeated := append([]string(nil), requests...)
	mu.Unlock()
	if strings.Join(repeated, "\n") != strings.Join(oldRequests, "\n") || modelCalls.Load() != 1 {
		t.Fatal("repeat changed input bytes or called model", repeated, modelCalls.Load())
	}
	fresh, err = cs.GetByID(ctx, c.ID)
	if err != nil || fresh.Config.Target.BaseURL != "http://changed.invalid" {
		t.Fatal("repeat overwrote editable settings", err)
	}
	for range 2 {
		if err = cs.DeleteRunInputs(ctx, c.ID, original.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = cs.ReadRunInputs(ctx, c.ID, original.ID, model.DefaultStorageLimits(), nil); !errors.Is(err, model.ErrRunInputsUnavailable) {
		t.Fatal("deleted snapshot remained readable", err)
	}
	if run, err := cs.GetRun(ctx, c.ID, original.ID); err != nil || run == nil || run.InputsRetained {
		t.Fatal("deleting inputs removed history", run, err)
	}
}

func waitRetainedRun(t *testing.T, store *CampaignStore, campaign string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c, err := store.GetByID(context.Background(), campaign)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status.Terminal() {
			if c.Status != model.CampaignFinished {
				t.Fatal("run failed", c.Status)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run completion timed out")
}
