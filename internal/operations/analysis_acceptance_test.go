package operations

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

// The first insert can fail before commit, after commit, or before visibility catches up.
type uncertainSingleHistory struct {
	mu            sync.Mutex
	row           *model.AnalysisRun
	begins, reads int
	commitFirst   bool
	hideFirstRead bool
	lostFinish    bool
	offline       atomic.Bool
	readStarted   chan struct{}
	readOnce      sync.Once
}

func (h *uncertainSingleHistory) BeginAnalysis(_ context.Context, _ string, r model.AnalysisRun) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.begins++
	if h.begins == 1 && !h.commitFirst {
		return errors.New("connection lost before insert acknowledgement")
	}
	if h.row == nil {
		h.row = &r
	}
	if h.begins == 1 {
		return errors.New("commit acknowledgement lost")
	}
	return nil
}

func (h *uncertainSingleHistory) GetAnalysis(context.Context, string, string) (*model.AnalysisRun, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	if h.readStarted != nil {
		h.readOnce.Do(func() { close(h.readStarted) })
	}
	if h.offline.Load() {
		return nil, errors.New("storage offline")
	}
	if h.row == nil || h.hideFirstRead && h.reads == 1 {
		return nil, nil
	}
	r := *h.row
	return &r, nil
}

func (h *uncertainSingleHistory) FinishAnalysis(_ context.Context, r model.AnalysisRun) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline.Load() {
		return errors.New("storage offline")
	}
	r.Input = h.row.Input
	h.row = &r
	if !h.lostFinish {
		h.lostFinish = true
		return errors.New("terminal acknowledgement lost")
	}
	return nil
}

func (*uncertainSingleHistory) ListAnalyses(context.Context, string, int, int) ([]model.AnalysisRun, error) {
	return nil, nil
}

func TestUncertainSingleAnalysisNeverInvokesModelOrLeavesRunning(t *testing.T) {
	for _, mode := range []string{"committed", "not_committed", "late_visibility"} {
		t.Run(mode, func(t *testing.T) {
			history := &uncertainSingleHistory{commitFirst: mode != "not_committed", hideFirstRead: mode == "late_visibility"}
			calls := 0
			service := NewEphemeral(Config{AnalysisHistory: history, Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) { calls++; return &model.LLMAnalysis{}, nil })})
			defer func() {
				if err := service.Close(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			_, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign"}, preparedAnalysisEvidence(&model.FindingEvidence{State: "ready"}))
			if err == nil || calls != 0 || history.row == nil || history.row.Status != "interrupted" || history.row.ErrorCode != "ACCEPTANCE_FAILED" || history.row.CompletedAt == nil || len(history.row.Input) == 0 {
				t.Fatal("uncertain acceptance lost its known unstarted outcome", err, calls, history.row)
			}
			wantBegins := 1
			if mode != "committed" {
				wantBegins = 2
			}
			if history.begins != wantBegins {
				t.Fatal("receipt retry was not bounded to the same accepted ID", history.begins)
			}
		})
	}
}

func TestUncertainSingleAnalysisRemainsOwnedDuringShutdown(t *testing.T) {
	history := &uncertainSingleHistory{commitFirst: true, readStarted: make(chan struct{})}
	history.offline.Store(true)
	service := NewEphemeral(Config{AnalysisHistory: history})
	t.Cleanup(func() { history.offline.Store(false); _ = service.Close(context.Background()) })
	result := make(chan error, 1)
	go func() {
		_, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign"}, preparedAnalysisEvidence(&model.FindingEvidence{State: "ready"}))
		result <- err
	}()
	waitBatchSignal(t, history.readStarted)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := service.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unresolved receipt escaped shutdown drain", err)
	}
	history.offline.Store(false)
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("uncertain request reported success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("accepted history was abandoned")
	}
	if err := service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if history.row.Status != "interrupted" {
		t.Fatal(history.row.Status)
	}
}

// A direct call cannot bypass capacity already occupied by other entry points.
func TestDirectAndMCPAnalysisShareCapacity(t *testing.T) {
	campaign := &backendCampaigns{id: uuid.NewString()}
	campaign.backend.Store("")
	findings, artifacts, dir, ids := backendEvidence(t, campaign.id)
	reports := &backendReportStore{}
	entered, unblock := make(chan struct{}, 8), make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	service := NewEphemeral(Config{Campaigns: campaign, Findings: findings, Artifacts: artifacts, ArtifactDir: dir, LLMReports: reports, Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
		entered <- struct{}{}
		<-unblock
		return nil, errors.New("synthetic model failure after release")
	})})
	defer func() { release(); _ = service.Close(context.Background()) }()
	var tasks sync.WaitGroup
	for range 8 {
		tasks.Go(func() { _, _ = service.AnalyzeFinding(context.Background(), ids[0]) })
	}
	for range 8 {
		waitBatchSignal(t, entered)
	}
	if _, err := service.AnalyzeFinding(context.Background(), ids[0]); PublicError(err).Code != "LLM_BUSY" {
		t.Fatal("direct call bypassed shared capacity", err)
	}
	// Report generation cannot create a separate, unbounded lane to the same model.
	input := json.RawMessage(`[]`)
	report := model.LLMReport{ID: uuid.NewString(), Input: input, InputSHA256: reportHash(input), ModelRequested: "fixture/local"}
	generator := &backendReportGenerator{name: report.ModelRequested}
	service.runLLMReport(context.Background(), report, generator)
	saved, err := reports.GetLLMReport(context.Background(), report.ID)
	if err != nil || generator.calls.Load() != 0 || saved.Status != "failed" || saved.ErrorCode != "LLM_BUSY" || saved.OutcomeUnknown {
		t.Fatal("report bypassed shared capacity or implied an unknown model outcome", saved, err)
	}
	op, err := service.SubmitFindingAnalysis(context.Background(), "capacity-request", map[string]string{"finding_id": ids[0]}, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		row, err := service.Operation(context.Background(), op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State().Terminal() {
			if row.Status != "FAILED" || row.ErrorCode != "LLM_BUSY" {
				t.Fatal("MCP call bypassed shared capacity", row)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("MCP call did not report overload")
		case <-time.After(time.Millisecond):
		}
	}
	release()
	tasks.Wait()
}

type rejectedAnalysisHistory struct{ AnalysisStore }

func (*rejectedAnalysisHistory) BeginAnalysis(context.Context, string, model.AnalysisRun) error {
	return Fail("STORAGE_LIMIT", "analysis storage is full", KindStorageLimit)
}

// A definite quota rejection cannot have committed and needs no reconciliation reads.
func TestRejectedSingleAnalysisDoesNotReconcileOrInvokeModel(t *testing.T) {
	calls := 0
	service := NewEphemeral(Config{AnalysisHistory: &rejectedAnalysisHistory{}, Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
		calls++
		return nil, nil
	})})
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	_, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign"}, preparedAnalysisEvidence(&model.FindingEvidence{State: "ready"}))
	if PublicError(err).Kind != KindStorageLimit || calls != 0 {
		t.Fatal("definite rejection invoked external work", err, calls)
	}
}

// Existing history tests provide already prepared evidence through the same lane.
func preparedAnalysisEvidence(e *model.FindingEvidence) func(context.Context) (*model.FindingEvidence, error) {
	return func(context.Context) (*model.FindingEvidence, error) { return e, nil }
}
