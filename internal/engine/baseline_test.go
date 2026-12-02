package engine

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type captureBaselineWriter struct {
	snapshots []model.BaselineSnapshot
	err       error
}

func (w *captureBaselineWriter) Save(_ context.Context, snapshot model.BaselineSnapshot) error {
	w.snapshots = append(w.snapshots, snapshot)
	return w.err
}

func TestBaselinePersistencePreservesWireControlsTriageAndFreshDetection(t *testing.T) {
	var fixed atomic.Bool
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "fresh", Path: "/"})
			return
		}
		cookie, err := r.Cookie("sid")
		if err != nil || cookie.Value != "fresh" {
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("X-Probe") == "mutated" && !fixed.Load() {
			w.WriteHeader(403)
		}
		_, _ = w.Write([]byte(`{"value":1}`))
	}))
	defer server.Close()
	dictionary := mutate.NewDictionary()
	dictionary.AddGlobal("X-Probe", []string{"mutated"})
	pipeline := mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"dict_substitute"}, Intensity: 1}, mutate.PipelineResources{Dictionary: dictionary})
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}}, {RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Headers: map[string][]string{"X-Probe": {"original"}}}}}}
	var seed int64
	for ; seed < 1000; seed++ {
		result := pipeline.Mutate(model.CloneExchange(session.Entries[1]), rand.New(rand.NewSource(seed)), 1)
		if result.Exchange.Request.Headers["X-Probe"][0] == "mutated" {
			break
		}
	}
	if seed == 1000 {
		t.Fatal("no mutation seed")
	}
	cfg := model.AnomalyConfig{DetectStatusCodeChanges: true}
	task := SeedTask{Session: session, MutationSeed: seed, TargetExchange: 1, TargetEndpoint: endpoint.NewKey("GET", "/target")}
	run := func(writer BaselineWriter) (model.Finding, int64) {
		var finding model.Finding
		before := requests.Load()
		worker := NewWorker(WorkerConfig{CampaignID: "campaign", BaseURL: server.URL, ReqTimeoutMs: 1000, Pipeline: pipeline, AnomalyCfg: cfg, Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), TriageCfg: model.TriageConfig{ConfirmRuns: 3}, Campaigns: &mockCampaignStore{}, Artifacts: &mockArtifactStore{}, ArtifactDir: t.TempDir(), Logger: zerolog.Nop(), BaselineSnapshots: writer, BaselineMaxAge: time.Minute,
			Findings: &mockFindingStore{createFn: func(_ context.Context, f model.Finding) error { finding = f; return nil }, updateStatusFn: func(_ context.Context, _ string, status model.FindingStatus) error {
				finding.Status = status
				return nil
			}}})
		worker.processTask(context.Background(), task)
		return finding, requests.Load() - before
	}
	without, originalCount := run(nil)
	writer := &captureBaselineWriter{}
	with, persistedCount := run(writer)
	// Timing is measured independently and can vary under CI load. Compare the
	// saved rule, outcomes, roles and counts without requiring identical clocks.
	semanticEvidence := func(e *model.FormalEvidence) *model.FormalEvidence {
		if e == nil {
			return nil
		}
		copy := *e
		copy.Samples = append([]model.FormalSample(nil), e.Samples...)
		for i := range copy.Samples {
			copy.Samples[i].ObservedMs = 0
		}
		return &copy
	}
	if originalCount != 26 || persistedCount != originalCount || without.Status != model.FindingConfirmed || with.Status != without.Status || !reflect.DeepEqual(semanticEvidence(without.Details.FormalEvidence), semanticEvidence(with.Details.FormalEvidence)) || without.Details.RuleID != with.Details.RuleID {
		t.Fatalf("persistence changed requests or triage: %d/%d %+v %+v", originalCount, persistedCount, without, with)
	}
	if len(writer.snapshots) != 1 || writer.snapshots[0].SampleCount != 3 || writer.snapshots[0].StatusCodes[0] != 200 || writer.snapshots[0].PrefixLength != 2 || writer.snapshots[0].Quality != "ready" {
		t.Fatal("did not persist control-only baseline", writer.snapshots)
	}
	previous := writer.snapshots[0]
	fixed.Store(true)
	fixedFinding, fixedCount := run(writer)
	if fixedFinding.ID != "" || fixedCount != 8 || len(writer.snapshots) != 2 || !writer.snapshots[1].MeasuredAt.After(previous.MeasuredAt) {
		t.Fatal("history replaced fresh controls or confirmed fixed target", fixedFinding, fixedCount, writer.snapshots)
	}
	writer.err = errors.New("db offline")
	fixed.Store(false)
	failedStorage, failedCount := run(writer)
	if failedStorage.Status != model.FindingConfirmed || failedCount != originalCount {
		t.Fatal("storage failure changed confirmation", failedStorage, failedCount)
	}
}

func TestBaselinePersistenceUsesCampaignConfigurationInEngine(t *testing.T) {
	var wireCount atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		wireCount.Add(1)
		_, _ = w.Write([]byte(`{"value":1}`))
	}))
	defer server.Close()
	writer := &captureBaselineWriter{}
	var done sync.WaitGroup
	done.Add(1)
	campaigns := &mockCampaignStore{updateStatusFn: func(_ context.Context, _ string, _, new model.CampaignStatus) (bool, error) {
		if new == model.CampaignFinished {
			done.Done()
		}
		return true, nil
	}}
	engine := NewEngine(campaigns, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop(), WithBaselineRepository(writer))
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "a=original"}}}}
	config := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Baseline: model.BaselineConfig{MaxAgeSeconds: 37}, Limits: model.CampaignLimits{Workers: 1, RPS: 10000, MaxTests: 1, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{PathQuery: true, URI: []string{"query_param"}, Intensity: 1}, Anomaly: model.AnomalyConfig{DetectStatusCodeChanges: true}}
	engine.runCampaign(context.Background(), "campaign", config, []model.RecordingSession{session}, nil, nil)
	done.Wait()
	if len(writer.snapshots) != 1 || writer.snapshots[0].ExpiresAt.Sub(writer.snapshots[0].MeasuredAt) != 37*time.Second || wireCount.Load() != 4 {
		data, _ := json.Marshal(writer.snapshots)
		t.Fatal(string(data), wireCount.Load())
	}
}
