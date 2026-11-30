package operations

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

type uncertainBatch struct {
	backendBatchStore
	lost     atomic.Bool
	onCommit func()
}

func (s *uncertainBatch) CreateBatch(ctx context.Context, j model.AnalysisJob, in model.AnalysisBatchInput, key, fp string) (*model.AnalysisJob, bool, error) {
	if old, err := s.LookupAnalysisBatch(ctx, key, fp); old != nil || err != nil {
		return old, false, err
	}
	row, created, err := s.backendBatchStore.CreateBatch(ctx, j, in, key, fp)
	if s.lost.CompareAndSwap(false, true) {
		if s.onCommit != nil {
			s.onCommit()
		}
		return nil, false, errors.New("lost commit acknowledgement")
	}
	return row, created, err
}

type retryHistory struct {
	backendHistory
	unavailable atomic.Bool
	failed      chan struct{}
	once        sync.Once
}

func (h *retryHistory) FinishAnalysis(ctx context.Context, r model.AnalysisRun) error {
	if h.unavailable.Load() {
		h.once.Do(func() { close(h.failed) })
		return errors.New("storage offline")
	}
	return h.backendHistory.FinishAnalysis(ctx, r)
}

// Lost acceptance acknowledgements and concurrent retries never duplicate model effects.
func TestBatchUncertainAcceptanceAndResultPersistence(t *testing.T) {
	campaign := &backendCampaigns{id: uuid.NewString()}
	campaign.backend.Store("local")
	findings, artifacts, dir, ids := backendEvidence(t, campaign.id)
	analyzer := &backendAnalyzer{name: "fixture/frozen"}
	store := &uncertainBatch{}
	history := &retryHistory{backendHistory: backendHistory{batch: &store.backendBatchStore}, failed: make(chan struct{})}
	history.unavailable.Store(true)
	s := NewEphemeral(Config{Campaigns: campaign, Findings: findings, Artifacts: artifacts, ArtifactDir: dir, AnalysisHistory: history, BatchJobs: store, Analyzer: analyzer})
	t.Cleanup(func() { history.unavailable.Store(false); _ = s.Close(context.Background()) })
	in := model.AnalysisBatchInput{Mode: "reanalyze", FindingIDs: ids[:1]}
	if _, err := s.StartAnalysisBatch(context.Background(), campaign.id, "lost-batch", in); err == nil {
		t.Fatal("uncertain write reported success")
	}
	// A retry must use the frozen provider even after configuration has changed.
	s.backendRegistry.cfg.Analyzer = nil
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() {
			_, err := s.StartAnalysisBatch(context.Background(), campaign.id, "lost-batch", in)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	waitBatchSignal(t, history.failed)
	if analyzer.calls.Load() != 1 {
		t.Fatal("model call repeated", analyzer.calls.Load())
	}
	history.unavailable.Store(false)
	deadline := time.After(2 * time.Second)
	for {
		store.mu.Lock()
		terminal := store.job.Terminal()
		store.mu.Unlock()
		if terminal {
			break
		}
		select {
		case <-deadline:
			t.Fatal("batch result was abandoned")
		case <-time.After(time.Millisecond):
		}
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if analyzer.calls.Load() != 1 || len(history.runs) != 1 || history.runs[0].Status != "succeeded" {
		t.Fatal("incorrect persisted result")
	}
}

type uncertainReport struct {
	backendReportStore
	lost        atomic.Bool
	unavailable atomic.Bool
	failed      chan struct{}
	once        sync.Once
	onCommit    func()
}

func (s *uncertainReport) CreateLLMReport(ctx context.Context, r model.LLMReport) (*model.LLMReport, bool, error) {
	if old, err := s.LookupLLMReport(ctx, r.KeyHash); old != nil || err != nil {
		return old, false, err
	}
	row, created, err := s.backendReportStore.CreateLLMReport(ctx, r)
	if s.lost.CompareAndSwap(false, true) {
		if s.onCommit != nil {
			s.onCommit()
		}
		return nil, false, errors.New("lost commit acknowledgement")
	}
	return row, created, err
}
func (s *uncertainReport) FinishLLMReport(ctx context.Context, r model.LLMReport) error {
	if s.unavailable.Load() {
		s.once.Do(func() { close(s.failed) })
		return errors.New("storage offline")
	}
	return s.backendReportStore.FinishLLMReport(ctx, r)
}

// Lost acknowledgements at shutdown are read back without starting the model.
func TestLLMShutdownSettlesUnacknowledgedAcceptance(t *testing.T) {
	for _, beforeRegistration := range []bool{true, false} {
		name := "before retry"
		if beforeRegistration {
			name = "before registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("batch", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					campaign := &backendCampaigns{id: uuid.NewString()}
					findings, artifacts, dir, ids := backendEvidence(t, campaign.id)
					store := &uncertainBatch{}
					analyzer := &backendAnalyzer{name: "fixture/local"}
					s := NewEphemeral(Config{Campaigns: campaign, Findings: findings, Artifacts: artifacts, ArtifactDir: dir,
						AnalysisHistory: &backendHistory{batch: &store.backendBatchStore}, BatchJobs: store, Analyzer: analyzer})
					if beforeRegistration {
						store.onCommit = s.BeginShutdown
					}
					_, err := s.StartAnalysisBatch(ctx, campaign.id, "shutdown-lost-batch", model.AnalysisBatchInput{FindingIDs: ids[:1]})
					if err == nil {
						t.Fatal("expected lost acknowledgement")
					}
					if err := s.Close(ctx); err != nil {
						t.Fatal(err)
					}
					if store.job.Status != "interrupted" || store.job.ErrorCode != "SHUTDOWN" || analyzer.calls.Load() != 0 {
						t.Fatal("batch was not settled without an external effect", store.job.Status, store.job.ErrorCode)
					}
				})
			})
			t.Run("report", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					snapshot := operationReportSnapshot()
					store := &uncertainReport{}
					generator := &backendReportGenerator{name: "fixture/local"}
					s := NewEphemeral(Config{Campaigns: &backendCampaigns{id: snapshot.Campaign.ID},
						Reports:    reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }),
						LLMReports: store, ReportGenerator: generator})
					if beforeRegistration {
						store.onCommit = s.BeginShutdown
					}
					_, err := s.StartLLMReport(ctx, snapshot.Campaign.ID, "shutdown-lost-report", model.LLMReportInput{})
					if err == nil {
						t.Fatal("expected lost acknowledgement")
					}
					if err := s.Close(ctx); err != nil {
						t.Fatal(err)
					}
					row, _ := store.GetLLMReport(ctx, "")
					if row == nil || row.Status != "interrupted" || row.ErrorCode != "SHUTDOWN" || row.OutcomeUnknown || generator.calls.Load() != 0 {
						t.Fatalf("report was not settled without an external effect: %+v", row)
					}
				})
			})
		})
	}
}

func TestReportUncertainAcceptanceAndShutdownDrain(t *testing.T) {
	snapshot := operationReportSnapshot()
	campaign := &backendCampaigns{id: snapshot.Campaign.ID}
	campaign.backend.Store("local")
	generator := &backendReportGenerator{name: "fixture/frozen"}
	store := &uncertainReport{failed: make(chan struct{})}
	store.unavailable.Store(true)
	s := NewEphemeral(Config{Campaigns: campaign, Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }), LLMReports: store, ReportGenerator: generator})
	t.Cleanup(func() { store.unavailable.Store(false); _ = s.Close(context.Background()) })
	if _, err := s.StartLLMReport(context.Background(), campaign.id, "lost-report", model.LLMReportInput{}); err == nil {
		t.Fatal("uncertain report accepted as known")
	}
	// Automatic reconciliation must assign an executor even without a client retry.
	waitBatchSignal(t, store.failed)
	for range 10 {
		if _, err := s.StartLLMReport(context.Background(), campaign.id, "lost-report", model.LLMReportInput{}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("pending result escaped drain", err)
	}
	store.unavailable.Store(false)
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	row, _ := store.GetLLMReport(context.Background(), "")
	if row.Status != "succeeded" || row.Content != "Synthetic advisory report" || generator.calls.Load() != 1 {
		t.Fatal("generation repeated or result lost", row.Status, generator.calls.Load())
	}
}

// Shutdown reports an unsaved result instead of silently claiming durable completion.
func TestReportPermanentOutageIsVisibleAtShutdown(t *testing.T) {
	snapshot := operationReportSnapshot()
	campaign := &backendCampaigns{id: snapshot.Campaign.ID}
	campaign.backend.Store("local")
	generator := &backendReportGenerator{name: "fixture/local"}
	store := &uncertainReport{failed: make(chan struct{})}
	store.lost.Store(true)
	store.unavailable.Store(true)
	s := NewEphemeral(Config{Campaigns: campaign, Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }), LLMReports: store, ReportGenerator: generator})
	if _, err := s.StartLLMReport(context.Background(), campaign.id, "permanent-outage", model.LLMReportInput{}); err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, store.failed)
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unsaved completion was hidden", err)
	}
	row, _ := store.GetLLMReport(context.Background(), "")
	if row.Status == "succeeded" || generator.calls.Load() != 1 {
		t.Fatal("unsaved result was reported as persisted or generation repeated")
	}
}

// A delayed reconciler cannot reopen a receipt after a definite admission rejection.
func TestLLMRejectedSubmissionFencesLateWaiters(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	calls := 0
	rejected := Fail("LLM_REPORT_BUSY", "capacity reached", KindBusy)
	item := &llmSubmission{fingerprint: "same", gate: make(chan struct{}, 1), attempt: func(context.Context) (any, error) { calls++; return nil, rejected }}
	s.admissions = map[string]*llmSubmission{"fixture": item}
	for range 2 {
		if _, err := s.retryLLM(context.Background(), "fixture", item); err != rejected {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatal("a retired submission repeated admission", calls)
	}
}

// Concurrent observers of one uncertain LLM receipt cannot create unlimited waiters.
func TestPendingLLMAcceptanceHasBoundedWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewEphemeral(Config{})
		defer func() { _ = s.Close(context.Background()) }()
		gate := make(chan struct{}, 1)
		gate <- struct{}{}
		s.admissions = map[string]*llmSubmission{"pending": {fingerprint: "same", gate: gate, attempt: func(context.Context) (any, error) { return &model.AnalysisJob{}, nil }}}
		results := make(chan error, 32)
		for range 32 {
			go func() {
				_, found, err := s.pendingLLM(context.Background(), "pending", "same")
				if !found {
					err = errors.New("receipt missing")
				}
				results <- err
			}()
		}
		synctest.Wait()
		if len(results) != 16 {
			t.Fatal("LLM admission waiters unbounded", len(results))
		}
		for range 16 {
			if err := <-results; PublicError(err).Code != "BUSY" {
				t.Fatal(err)
			}
		}
		<-gate
		for range 16 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
	})
}
