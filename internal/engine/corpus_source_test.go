package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

func engineSnapshot(t *testing.T, sessions []model.RecordingSession) *corpus.Snapshot {
	t.Helper()
	l := model.DefaultStorageLimits()
	l.CorpusCacheBytes = 100
	s, err := corpus.NewSnapshot(l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, session := range sessions {
		if err := s.Append(context.Background(), session); err != nil {
			t.Fatal(err)
		}
	}
	s.Seal()
	return s
}

func TestSnapshotPlannerMatchesFullCorpusForFixedSeed(t *testing.T) {
	sessions := performanceSeeds(1000)
	s := engineSnapshot(t, sessions)
	a, err := NewEndpointPlanner(sessions, nil, 2, 42)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewEndpointPlanner(s.Index(), nil, 2, 42)
	if err != nil {
		t.Fatal(err)
	}
	for range 3000 {
		ak, ar := a.Pick()
		bk, br := b.Pick()
		if ak != bk || ar != br {
			t.Fatal("lazy index changed endpoint selection")
		}
	}
}

func TestSnapshotWorkerPreservesWireMutationAndRecordedState(t *testing.T) {
	var mu sync.Mutex
	var wire []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		wire = append(wire, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Cookie")+" "+string(body))
		mu.Unlock()
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "recorded-state", Path: "/"})
		}
		w.WriteHeader(204)
	}))
	defer target.Close()
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{
		{RequestID: "login", Request: model.RequestData{Method: "GET", Path: "/login"}},
		{RequestID: "item", Request: model.RequestData{Method: "POST", Path: "/item", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"name":"original","id":9007199254740993}`))}},
	}}
	s := engineSnapshot(t, []model.RecordingSession{session})
	for _, mode := range []bool{false, true} {
		for pass := range 2 {
			pipeline := newCampaignPipeline(model.MutationConfig{JSONBody: true, JSON: []string{"boundary_values"}, Intensity: 1})
			cfg := WorkerConfig{CampaignID: "campaign", BaseURL: target.URL, Pipeline: pipeline, Replayer: replayer.New(nil, zerolog.Nop()), Detector: anomaly.NewMultiDetector(model.AnomalyConfig{}, zerolog.Nop()), Triager: triage.NewTriager(), Campaigns: &mockCampaignStore{}, ReqTimeoutMs: 1000, Logger: zerolog.Nop()}
			if pass == 1 {
				cfg.Source = s
			}
			w := NewWorker(cfg)
			w.processTask(context.Background(), SeedTask{Session: session, MutationSeed: 42, SessionMode: mode, TargetExchange: 1})
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(wire) != 8 || !reflect.DeepEqual(wire[0:2], wire[2:4]) || !reflect.DeepEqual(wire[4:6], wire[6:8]) {
		t.Fatal("source changed replay order/state or mutation", wire)
	}
	if s.Stats().Loads != 2 {
		t.Fatal("oversize lease not released after task", s.Stats())
	}
}

type brokenCorpusSource struct {
	corpus.MemorySource
	closed bool
}

func (*brokenCorpusSource) Borrow(context.Context, int) (model.RecordingSession, func(), error) {
	return model.RecordingSession{}, nil, errors.New("snapshot unavailable")
}
func (s *brokenCorpusSource) Close() error { s.closed = true; return nil }

func TestCampaignCorpusReadFailureFailsWithoutRequestsAndFreezesStats(t *testing.T) {
	cs := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	var finalStatus model.CampaignStatus
	cs.updateStatusFn = func(_ context.Context, _ string, _ model.CampaignStatus, next model.CampaignStatus) (bool, error) {
		finalStatus = next
		return true, nil
	}
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	s := &brokenCorpusSource{MemorySource: corpus.MemorySource{Sessions: performanceSeeds(1)}}
	cfg := model.CampaignConfig{Limits: model.CampaignLimits{Workers: 2, MaxTests: 10}}
	e.runCampaignSource(context.Background(), "broken", &preparedRun{config: cfg, source: s, pipeline: newCampaignPipeline(cfg.Mutations)})
	if !s.closed || cs.snapshot.RequestsAttempted != 0 || cs.snapshot.TasksFailed == 0 {
		t.Fatal(cs.snapshot)
	}
	if finalStatus != model.CampaignFailed {
		t.Fatal("corpus failure reported as success", finalStatus)
	}
}

func TestCorpusStatsFreezeDropsSourceHook(t *testing.T) {
	s := engineSnapshot(t, performanceSeeds(1))
	tracker := &executionTracker{}
	tracker.setCorpusSource(s)
	if !tracker.snapshot().Corpus.Available {
		t.Fatal("missing running stats")
	}
	_ = s.Close()
	tracker.freezeCorpusSource()
	if tracker.corpusSnapshot != nil || !tracker.snapshot().Corpus.Closed {
		t.Fatal("source retained or final stats lost")
	}
}
