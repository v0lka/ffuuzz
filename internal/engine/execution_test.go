package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type executionCampaignStore struct {
	*mockCampaignStore
	mu              sync.Mutex
	snapshot        model.ExecutionStats
	trafficSnapshot model.ExecutionStats
	flushes         int
	badContext      bool
	config          model.CampaignConfig
}

func (s *executionCampaignStore) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &model.Campaign{ID: id, Config: s.config, Execution: s.snapshot, Traffic: s.trafficSnapshot}, nil
}

func (s *executionCampaignStore) UpdateExecutionStats(ctx context.Context, _ string, stats model.ExecutionStats) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.badContext = s.badContext || ctx.Err() != nil
	s.snapshot = stats
	s.flushes++
	return nil
}

func TestCampaignCountsAndLimitsEverySessionRequestAndRedirect(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	engine := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{
		{RequestID: "a", Request: model.RequestData{Method: "GET", Path: "/redirect"}},
		{RequestID: "b", Request: model.RequestData{Method: "GET", Path: "/plain"}},
	}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 3, MaxTests: 4, RPS: 100, ReqTimeoutMs: 200}}
	start := time.Now()
	engine.runCampaign(context.Background(), "campaign", cfg, []model.RecordingSession{session}, nil, nil)
	s := store.snapshot
	if calls.Load() != 12 || s.RequestsAttempted != 12 || s.RequestsSent != 12 || s.ResponsesReceived != 12 || s.RequestErrors != 0 || s.RequestsUnsent != 0 {
		t.Fatalf("wire accounting: calls=%d stats=%+v", calls.Load(), s)
	}
	if !s.Available || s.TasksGenerated != 4 || s.TasksAttempted != 4 || s.TasksCompleted != 4 || s.TasksFailed != 0 || s.TasksSkipped != 0 || s.MutationAttempts != 8 || s.MutationsSkipped != 8 || s.MutationsApplied != 0 {
		t.Fatalf("task/generation accounting: %+v", s)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("workers or redirects bypassed campaign rate: %v", elapsed)
	}
	if store.flushes == 0 || store.badContext {
		t.Fatal("missing final persistent snapshot")
	}
}

func TestStoppedCampaignAccountsForQueuedTasksAndUnsentRequests(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = w.Write([]byte("ok")) }))
	defer server.Close()
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	engine := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 10, RPS: 1, ReqTimeoutMs: 200}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	engine.runCampaign(ctx, "campaign", cfg, []model.RecordingSession{session}, nil, nil)
	s := store.snapshot
	if calls.Load() != 1 || s.RequestsSent != 1 || s.RequestsUnsent != 1 || s.TasksFailed < 1 || s.TasksSkipped < 1 || s.TasksGenerated != s.TasksAttempted+s.TasksSkipped || s.TasksAttempted != s.TasksCompleted+s.TasksFailed {
		t.Fatalf("stopping lost queued work: calls=%d stats=%+v", calls.Load(), s)
	}
}

func TestAutomaticControlsAndConfirmationShareCampaignTraffic(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/target" && r.Header.Get("X-Probe") == "" {
			_, _ = w.Write([]byte("fatal"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}, config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 100}}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	registry.global, registry.adaptive = NewLimiter(100), true
	traffic, release := registry.forCampaign("campaign", 100)
	defer checkTrafficRelease(t, release)
	tracker := traffic.tracker
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = traffic.policy
	cfg := model.AnomalyConfig{RegexPatterns: []string{"fatal"}}
	var created, confirmed int
	var finding model.Finding
	var artifact model.Artifact
	var reproduceStatus string
	dir := t.TempDir()
	findings := &mockReproduceFindingStore{
		createFn: func(_ context.Context, f model.Finding) error {
			created++
			finding = f
			if f.Status == model.FindingConfirmed {
				confirmed++
			}
			return nil
		},
		updateStatusFn: func(_ context.Context, _ string, s model.FindingStatus) error {
			if s == model.FindingConfirmed {
				confirmed++
			}
			return nil
		},
		getByIDFn:            func(context.Context, string) (*model.Finding, error) { return &finding, nil },
		setReproduceStatusFn: func(_ context.Context, _ string, s string) error { reproduceStatus = s; return nil },
	}
	artifacts := &mockReproduceArtifactStore{
		createFn:         func(_ context.Context, a model.Artifact) error { artifact = a; return nil },
		getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &artifact, nil },
	}
	worker := NewWorker(WorkerConfig{CampaignID: "campaign", BaseURL: server.URL, ArtifactDir: dir, execution: tracker,
		Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
		Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg, Triager: triage.NewTriager(), Replayer: rep,
		Campaigns: store, Artifacts: artifacts, ReqTimeoutMs: 200, TriageCfg: model.TriageConfig{ConfirmRuns: 3}, Logger: zerolog.Nop(), Findings: findings,
	})
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{
		{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}},
		{RequestID: "probe", Request: model.RequestData{Method: "GET", Path: "/target", Headers: http.Header{"X-Probe": {"original"}}}},
	}}
	start := time.Now()
	worker.processTask(context.Background(), SeedTask{Session: session, TargetExchange: 1, MutationSeed: 0})
	s := tracker.snapshot()
	// 2 candidate requests + 3 live-control prefixes of 2 requests +
	// 3 control/candidate/control series, each replaying a 2-request prefix.
	if created != 1 || confirmed != 1 || calls.Load() != 26 || s.RequestsAttempted != 26 || s.RequestsSent != 26 || s.ResponsesReceived != 26 || s.RequestErrors != 0 {
		t.Fatalf("control accounting/verdict: created=%d confirmed=%d wire=%d stats=%+v", created, confirmed, calls.Load(), s)
	}
	if time.Since(start) < 230*time.Millisecond {
		t.Fatal("control or confirmation bypassed rate limit")
	}
	if s.AdaptiveRate.ControlSamples != 3 || s.AdaptiveRate.Reductions != 0 {
		t.Fatalf("healthy controls changed rate/verdict: %+v", s.AdaptiveRate)
	}
	checkTrafficRelease(t, release) // campaign ends; counters persist, the next job keeps its rate state
	reproduce := NewReproduceWorker(findings, artifacts, dir, zerolog.Nop())
	reproduce.trafficForCampaign = registry.forReproduce
	reproduce.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
	if reproduceStatus != string(model.ReproduceConfirmed) || calls.Load() != 44 || store.trafficSnapshot.RequestsSent != 44 || store.trafficSnapshot.RequestsAttempted != 44 || store.trafficSnapshot.TasksAttempted != 1 {
		t.Fatalf("manual reproduction lost rate/counters/criterion: verdict=%s wire=%d stats=%+v", reproduceStatus, calls.Load(), store.trafficSnapshot)
	}
}

func TestUnreachedMutationDoesNotReceiveApplicationCredit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()
	tracker := &executionTracker{}
	intensity := NewIntensityTracker()
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{Observe: tracker.request}
	worker := NewWorker(WorkerConfig{CampaignID: "campaign", BaseURL: server.URL, execution: tracker,
		Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
		Detector: anomaly.NewMultiDetector(model.AnomalyConfig{}, zerolog.Nop()), Triager: triage.NewTriager(), Replayer: rep,
		Campaigns: &mockCampaignStore{}, Findings: &mockFindingStore{}, Artifacts: &mockArtifactStore{}, ReqTimeoutMs: 200, IntensityTracker: intensity, Logger: zerolog.Nop(),
	})
	session := model.RecordingSession{Entries: []model.Exchange{
		{Request: model.RequestData{Method: "GET", Path: "/fail"}},
		{Request: model.RequestData{Method: "GET", Path: "/never", Headers: http.Header{"X-Probe": {"original"}}}},
	}}
	worker.processTask(context.Background(), SeedTask{Session: session, TargetExchange: 1, MutationSeed: 0})
	s := tracker.snapshot()
	if s.TasksFailed != 1 || s.TasksCompleted != 0 || s.MutationsApplied != 1 || s.RequestsAttempted != 1 || s.RequestErrors != 1 {
		t.Fatalf("unreached mutation: %+v", s)
	}
	if intensity.operators["header"].applications != 0 {
		t.Fatal("unsent mutation received productivity credit")
	}
}

func TestExecutionFinalFlushSurvivesCancellationAndIsIdempotent(t *testing.T) {
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	tracker := &executionTracker{}
	tracker.taskStarted()
	tracker.taskFinished(true)
	finish := persistExecutionStats(store, "campaign", tracker, zerolog.Nop())
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if store.flushes != 1 || store.badContext || store.snapshot.TasksFailed != 1 {
		t.Fatalf("final flush: %+v", store)
	}
}

func TestQueuedTimeoutCampaignKeepsControlledVerdict(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Probe") == "" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	tracker := &executionTracker{}
	limiter := NewLimiter(20)
	defer limiter.Close()
	rate := newAdaptiveRate(limiter, 20, model.AdaptiveRateStats{})
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{Wait: limiter.Acquire, Observe: tracker.request, Completed: rate.observeResult, ControlCompleted: rate.observeControl}
	cfg := model.AnomalyConfig{}
	var confirmed int
	worker := NewWorker(WorkerConfig{CampaignID: "campaign", BaseURL: server.URL, ArtifactDir: t.TempDir(), execution: tracker,
		Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
		Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg, Triager: triage.NewTriager(), Replayer: rep,
		Campaigns: &mockCampaignStore{}, Artifacts: &mockArtifactStore{}, ReqTimeoutMs: 40, TriageCfg: model.TriageConfig{ConfirmRuns: 3}, Logger: zerolog.Nop(),
		Findings: &mockFindingStore{createFn: func(_ context.Context, f model.Finding) error {
			if f.Status == model.FindingConfirmed {
				confirmed++
			}
			return nil
		}, updateStatusFn: func(_ context.Context, _ string, s model.FindingStatus) error {
			if s == model.FindingConfirmed {
				confirmed++
			}
			return nil
		}},
	})
	session := model.RecordingSession{Entries: []model.Exchange{{RequestID: "probe", Request: model.RequestData{Method: "GET", Path: "/target", Headers: http.Header{"X-Probe": {"original"}}}}}}
	worker.processTask(context.Background(), SeedTask{Session: session, MutationSeed: 0})
	s := tracker.snapshot()
	if confirmed != 1 || calls.Load() != 10 || s.RequestsSent != 10 || s.RequestErrors != 4 || s.TasksFailed != 1 {
		t.Fatalf("queue changed controlled timeout: confirmed=%d wire=%d stats=%+v", confirmed, calls.Load(), s)
	}
	if rate.snapshot().Reductions != 0 {
		t.Fatal("candidate timeout was mistaken for target overload")
	}
}
