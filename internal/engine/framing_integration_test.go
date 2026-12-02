package engine

import (
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

func TestRawFramingFindingArtifactAndReproduction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer server.Close()
	pipeline := newCampaignPipeline(model.MutationConfig{Headers: true, Header: []string{"conflicting"}, AllowMalformedHeaders: true, Intensity: 1})
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{RequestID: "probe", Request: model.RequestData{Method: "POST", Path: "/probe", BodyB64: "YWJj"}}}}
	var seed int64
	for seed = 0; seed < 100; seed++ {
		result := pipeline.Mutate(session.Entries[0], rand.New(rand.NewSource(seed)), 1)
		if result.Exchange.Request.HTTP1Framing == "conflicting_content_length" {
			break
		}
	}
	if seed == 100 {
		t.Fatal("campaign flag did not activate raw framing")
	}
	dir := t.TempDir()
	var finding model.Finding
	var artifact model.Artifact
	status := model.FindingUnconfirmed
	cfg := model.AnomalyConfig{DetectStatusCodeChanges: true}
	worker := NewWorker(WorkerConfig{CampaignID: "framing", BaseURL: server.URL, ArtifactDir: dir, Pipeline: pipeline, Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg, Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), Campaigns: &mockCampaignStore{}, Logger: zerolog.Nop(), ReqTimeoutMs: 1000, TriageCfg: model.TriageConfig{ConfirmRuns: 3},
		Findings: &mockFindingStore{createFn: func(_ context.Context, f model.Finding) error { finding = f; status = f.Status; return nil }, updateStatusFn: func(_ context.Context, _ string, value model.FindingStatus) error { status = value; return nil }}, Artifacts: &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error { artifact = a; return nil }}})
	worker.processTask(context.Background(), SeedTask{Session: session, TargetExchange: 0, MutationSeed: seed})
	if finding.Type != model.FindingStatusCodeChange || status != model.FindingConfirmed || finding.Reproducibility != 1 {
		t.Fatalf("framing outcome not confirmed: %+v", finding)
	}
	data, err := os.ReadFile(filepath.Join(dir, artifact.FilePath))
	if err != nil {
		t.Fatal(err)
	}
	var payload model.ArtifactPayload
	if err = json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Session.Entries[0].Request.HTTP1Framing != "conflicting_content_length" || payload.MutationTrace == nil || len(payload.MutationTrace.ChangesByExchange[0]) < 2 {
		t.Fatal("framing replay instructions lost")
	}
	reproduceStatus := ""
	reproducer := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &finding, nil }, setReproduceStatusFn: func(_ context.Context, _ string, s string) error { reproduceStatus = s; return nil }}, &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &artifact, nil }}, dir, zerolog.Nop())
	reproducer.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
	if reproduceStatus != string(model.ReproduceConfirmed) {
		t.Fatal("saved raw framing did not reproduce", reproduceStatus)
	}
	// Keep a direct mutator check alongside the campaign wiring assertion.
	if r := (&mutate.HeaderMutator{EnabledOps: []string{"conflicting"}}).Mutate(session.Entries[0], rand.New(rand.NewSource(seed)), 1); r.Status != mutate.MutationSkipped {
		t.Fatal("malformed headers enabled without opt-in")
	}
}
