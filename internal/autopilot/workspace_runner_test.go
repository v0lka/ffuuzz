package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func workspaceAwait(t *testing.T, f fixture, condition func(*contract.View) bool) *contract.View {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		view, err := f.service.Get(context.Background(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		if condition(view) {
			return view
		}
		time.Sleep(5 * time.Millisecond)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	t.Fatalf("workspace did not reach expected state: %+v", view.Document)
	return nil
}

func TestWorkspacePlanWaitsForExplicitStartAndDuplicateDoesNotInfer(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) == 1 {
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		}
		return plannerFinish(t, "Ready for explicit Start"), nil
	}))
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	key := uuid.NewString()
	result, err := w.Plan(context.Background(), f.id, key)
	if err != nil || !result.Accepted || result.Turn == nil || result.Turn.ID == "" {
		t.Fatal(result, err)
	}
	workspaceAwait(t, f, func(v *contract.View) bool {
		return v.Document.Task.State == contract.Ready && !workspacePlannerActive(&v.Document)
	})
	duplicate, err := w.Plan(context.Background(), f.id, key)
	if err != nil || duplicate.Turn.ID != result.Turn.ID || duplicate.Turn.Status != "completed" || calls.Load() != 1 || children.Load() != 0 {
		t.Fatal(duplicate, err, calls.Load(), children.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if !view.Document.Task.StartedAt.IsZero() || view.Document.ReportSeal != nil {
		t.Fatal("planning caused target execution or report publication")
	}
}

func TestWorkspaceStartDuringPlanningReplyAndOldPlanRetriesKeepExecutionPhase(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		switch calls.Add(1) {
		case 1:
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		case 2:
			return plannerResponse(t, "get_task_context", map[string]any{"offset": 0, "limit": 8}), nil
		case 3:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		}
		return plannerFinish(t, "Started analysis committed"), nil
	}))
	// The host now ends preparation without another model reply. Hold its
	// metadata completion instead, preserving the Start-versus-collector race.
	barrier := &workspacePreparedFinishBarrierStore{memoryStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.service.store = barrier
	var released sync.Once
	release := func() { released.Do(func() { close(barrier.release) }) }
	t.Cleanup(release)
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	planKey, startKey := uuid.NewString(), uuid.NewString()
	if result, err := w.Plan(context.Background(), f.id, planKey); err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	select {
	case <-barrier.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prepared-plan collector did not reach completion")
	}
	req := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	if result, err := w.Start(context.Background(), f.id, startKey, req); err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	release()
	for range 3 {
		if result, err := w.Plan(context.Background(), f.id, planKey); err != nil || !result.Accepted {
			t.Fatal("old planning receipt must remain observable", result, err)
		}
		if result, err := w.Start(context.Background(), f.id, startKey, req); err != nil || !result.Accepted {
			t.Fatal(result, err)
		}
	}
	if _, err := w.Plan(context.Background(), f.id, uuid.NewString()); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("fresh planning interaction admitted after Start", err)
	}
	view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Partial || calls.Load() != 4 || children.Load() != 2 {
		t.Fatal("old planning wakeup preempted Start", view.Document.Task, calls.Load(), children.Load())
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible {
		t.Fatal("Recon-only phase race silently bypassed required Reporter", report, err)
	}
}

type workspacePreparedFinishBarrierStore struct {
	*memoryStore
	entered, release chan struct{}
	once             atomic.Bool
}

func (s *workspacePreparedFinishBarrierStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind == "planner_completed" && s.once.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return s.memoryStore.Save(ctx, write)
}

type workspaceFinishFailureStore struct{ *memoryStore }

func (s workspaceFinishFailureStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind == "planner_completed" {
		return contract.Receipt{}, contract.ErrLimit
	}
	return s.memoryStore.Save(ctx, write)
}

type workspacePlanningBarrierStore struct {
	*memoryStore
	entered chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func (s *workspacePlanningBarrierStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind == "planner_started" && s.once.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return s.memoryStore.Save(ctx, write)
}

func TestWorkspacePlanningAdmissionCannotCrossCommittedStart(t *testing.T) {
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "Never admitted after Start"), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	barrier := &workspacePlanningBarrierStore{memoryStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.service.store = barrier
	w := &Workspace{service: f.service, planner: planner}
	result := make(chan error, 1)
	go func() { _, err := w.Plan(context.Background(), f.id, "racing-plan"); result <- err }()
	<-barrier.entered
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	close(barrier.release)
	if err := <-result; !errors.Is(err, contract.ErrConflict) && !errors.Is(err, context.Canceled) {
		t.Fatal("planning turn crossed committed Start", err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if calls.Load() != 0 || len(view.Document.PlannerTurns) != 0 {
		t.Fatal("planning dispatch reached model after Start", calls.Load(), view.Document.PlannerTurns)
	}
}

type workspaceReportPublishFailureStore struct {
	*memoryStore
	fail bool
}

func (s *workspaceReportPublishFailureStore) PutSnapshot(ctx context.Context, snapshot contract.Snapshot, epoch string) error {
	if s.fail && snapshot.Kind == "task_report" {
		return contract.ErrLimit
	}
	return s.memoryStore.PutSnapshot(ctx, snapshot, epoch)
}

func TestWorkspaceDuplicateStartCanRepairSealedReportWithoutInference(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	request := PlannerRequest{TaskID: f.id, Key: workspacePlannerKey(f.id, "start/start")}
	claim := uuid.NewString()
	accepted, err := f.service.beginPlannerTurn(context.Background(), plannerTurnRequest{Command: f.cmd(plannerKey(request)), ClaimID: claim})
	if err != nil {
		t.Fatal(err)
	}
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	if _, err := f.service.completePlannerTurn(context.WithValue(context.Background(), controlLeaseKey{}, lease), plannerFinishRequest{Command: f.cmd("planner-finished"), TurnID: accepted.EntityID, ClaimID: claim, Status: "completed", Reply: "Prior work settled"}); err != nil {
		t.Fatal(err)
	}
	source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	store := &workspaceReportPublishFailureStore{memoryStore: f.store, fail: true}
	f.service.store = store
	if _, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID}); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("missing failed publication", err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.ReportSeal == nil || view.Document.Task.State.Terminal() {
		t.Fatal("missing retained seal", view.Document)
	}
	sealed := view.Document.ReportSeal.ReportRef
	store.fail = false
	w := &Workspace{service: f.service, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if err := w.kick(f.id, "start/start"); err != nil {
		t.Fatal(err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Completed || view.Document.Task.ReportRef != sealed || len(view.Document.PlannerTurns) != 1 {
		t.Fatal("duplicate Start did not repair exact saved report", view.Document)
	}
}

type workspaceReportSourceFailureStore struct {
	*memoryStore
	fail   atomic.Bool
	writes atomic.Int32
}

func (s *workspaceReportSourceFailureStore) PutSnapshot(ctx context.Context, snapshot contract.Snapshot, epoch string) error {
	if snapshot.Kind == "report" {
		s.writes.Add(1)
		if s.fail.Load() {
			return contract.ErrLimit
		}
	}
	return s.memoryStore.PutSnapshot(ctx, snapshot, epoch)
}

func TestWorkspaceStartRetryRepairsUnsealedReportSourceWithoutRepeatingAnalysis(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		switch calls.Add(1) {
		case 1:
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		case 2:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		default:
			return plannerFinish(t, "Analysis complete"), nil
		}
	}))
	ctx := context.Background()
	prepared, err := planner.Run(ctx, PlannerRequest{TaskID: f.id, Key: "prepare", PlanningOnly: true})
	if err != nil || prepared.Status != "completed" {
		t.Fatal(prepared, err)
	}
	store := &workspaceReportSourceFailureStore{memoryStore: f.store}
	store.fail.Store(true)
	f.service.store = store
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	req := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	accepted, err := w.Start(ctx, f.id, "run", req)
	if err != nil || !accepted.Accepted {
		t.Fatal(accepted, err)
	}
	before := workspaceAwait(t, f, func(v *contract.View) bool {
		w.runnerMu.Lock()
		defer w.runnerMu.Unlock()
		return store.writes.Load() == 1 && w.runners[f.id] == nil && !workspacePlannerActive(&v.Document)
	})
	if before.Document.Task.State != contract.Running || before.Document.ReportSeal != nil || !workspaceAnalysisFinished(&before.Document) || calls.Load() != 3 || children.Load() != 2 {
		t.Fatal("did not reach source failure after settled analysis", before.Document.Task, calls.Load(), children.Load())
	}
	if turn, duplicate := findPlannerTurn(&before.Document, plannerHash(PlannerRequest{TaskID: f.id, Key: workspacePlannerKey(f.id, "start/run")})); !duplicate || turn.Status != "completed" {
		t.Fatal("source failure must follow a completed Start interaction", turn, duplicate)
	}
	store.fail.Store(false)
	duplicate, err := w.Start(ctx, f.id, "run", req)
	if err != nil || !duplicate.Accepted || *duplicate.Receipt != *accepted.Receipt {
		t.Fatal("retry lost the original Start receipt", duplicate, err)
	}
	after := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if after.Document.Task.State != contract.Partial || after.Document.Task.ReportRef == "" || store.writes.Load() != 2 || calls.Load() != 3 || children.Load() != 2 || after.Document.Task.Usage != before.Document.Task.Usage || len(after.Document.PlannerTurns) != len(before.Document.PlannerTurns) || len(after.Document.Delegations) != len(before.Document.Delegations) {
		t.Fatal("report repair repeated analysis or did not finalize", after.Document.Task, calls.Load(), children.Load(), store.writes.Load())
	}
	report, err := f.service.GetTaskReport(ctx, f.id, after.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible {
		t.Fatal("repair changed the Reporter fallback policy", report, err)
	}
	if duplicate, err := w.Start(ctx, f.id, "run", req); err != nil || !duplicate.Accepted {
		t.Fatal(duplicate, err)
	}
	if store.writes.Load() != 2 || calls.Load() != 3 || children.Load() != 2 {
		t.Fatal("terminal retry repeated completed work")
	}
}

func TestWorkspaceDuplicateStartDoesNotReportPendingAnalysisOrGuidance(t *testing.T) {
	for _, state := range []string{"pending-analysis", "guidance", "question"} {
		t.Run(state, func(t *testing.T) {
			f := foundation(t, true, 1)
			if state != "pending-analysis" {
				d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("recon"), PlanVersion: 1, StepID: f.steps[0].ID})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("recon-result"), DelegationID: d.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			claim := uuid.NewString()
			request := PlannerRequest{TaskID: f.id, Key: workspacePlannerKey(f.id, "start/start")}
			accepted, err := f.service.beginPlannerTurn(ctx, plannerTurnRequest{Command: f.cmd(plannerKey(request)), ClaimID: claim})
			if err != nil {
				t.Fatal(err)
			}
			lease := &controlLease{service: f.service}
			lease.active.Store(true)
			defer lease.active.Store(false)
			if _, err := f.service.completePlannerTurn(context.WithValue(ctx, controlLeaseKey{}, lease), plannerFinishRequest{Command: f.cmd("planner-finished"), TurnID: accepted.EntityID, ClaimID: claim, Status: "completed", Reply: "Prior interaction settled"}); err != nil {
				t.Fatal(err)
			}
			switch state {
			case "guidance":
				_, err = f.service.AddMessage(ctx, MessageRequest{Command: f.cmd("guidance"), Text: "Review the new guidance first"})
			case "question":
				_, err = f.service.AskQuestion(ctx, MessageRequest{Command: f.cmd("question"), Text: "Which saved inputs should be checked?"})
			}
			if err != nil {
				t.Fatal(err)
			}
			store := &workspaceReportSourceFailureStore{memoryStore: f.store}
			f.service.store = store
			w := &Workspace{service: f.service, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			if result, err := w.Start(ctx, f.id, "start", contract.AutopilotStartRequest{ExpectedRevision: 1, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil || !result.Accepted {
				t.Fatal(result, err)
			}
			w.runnerMu.Lock()
			workers := len(w.runners)
			w.runnerMu.Unlock()
			view, err := f.service.Get(ctx, f.id)
			if err != nil || workers != 0 || store.writes.Load() != 0 || view.Document.Task.ReportRef != "" || view.Document.ReportSeal != nil {
				t.Fatal("duplicate Start bypassed pending analysis or user input", workers, view, err)
			}
		})
	}
}

func TestWorkspacePlannerWaitReconcilesExitedOwnerWithoutInference(t *testing.T) {
	for _, failFinish := range []bool{false, true} {
		t.Run(map[bool]string{false: "settled", true: "persistence-unavailable"}[failFinish], func(t *testing.T) {
			var calls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "Never replayed"), nil
			}))
			if _, err := f.service.beginPlannerTurn(context.Background(), plannerTurnRequest{Command: f.cmd("orphan-planner"), ClaimID: uuid.NewString()}); err != nil {
				t.Fatal(err)
			}
			if failFinish {
				f.service.store = workspaceFinishFailureStore{f.store}
			}
			w := &Workspace{service: f.service, planner: planner}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := w.waitPlanner(ctx, f.id)
			if failFinish && !errors.Is(err, contract.ErrInterrupted) || !failFinish && err != nil || calls.Load() != 0 {
				t.Fatal("orphan observation blocked or replayed a model", err, calls.Load())
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if !failFinish && workspacePlannerActive(&view.Document) {
				t.Fatal("orphan turn remained running", view.Document.PlannerTurns)
			}
		})
	}
}

func TestWorkspaceOldReceiptCannotReplaceNewerPendingWakeup(t *testing.T) {
	f := foundation(t, true, 1)
	old, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("old-message"), Text: "Old guidance"})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("new-message"), Text: "New guidance"})
	if err != nil {
		t.Fatal(err)
	}
	pending := workspacePlannerKey(f.id, "message/new-message")
	run := &workspaceRun{pending: pending, pendingSeq: fresh.Seq, lastSeq: old.Seq}
	w := &Workspace{service: f.service, runners: map[string]*workspaceRun{f.id: run}}
	if err := w.kick(f.id, "message/old-message"); err != nil {
		t.Fatal(err)
	}
	if run.pending != pending || run.pendingSeq != fresh.Seq {
		t.Fatal("old command replaced newer pending guidance", run)
	}
}

func TestWorkspaceReportRepairDoesNotReplacePendingCommand(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	pending := workspacePlannerKey(f.id, "message/new-command")
	run := &workspaceRun{pending: pending, pendingSeq: view.Document.LastSeq, lastSeq: view.Document.LastSeq}
	w := &Workspace{service: f.service, runners: map[string]*workspaceRun{f.id: run}}
	if err := w.kick(f.id, "start/start"); err != nil {
		t.Fatal(err)
	}
	if run.pending != pending || run.pendingSeq != view.Document.LastSeq {
		t.Fatal("report repair replaced a newer accepted interaction", run)
	}
}

func TestWorkspaceNoProgressPublishesPartialWithoutModelPolling(t *testing.T) {
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "Could not choose useful next work"), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	key := uuid.NewString()
	req := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	if result, err := w.Start(context.Background(), f.id, key, req); err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Partial || view.Document.Task.ReportRef == "" || calls.Load() != 1 || children.Load() != 0 {
		t.Fatal(view.Document.Task, calls.Load(), children.Load())
	}
	if result, err := w.Start(context.Background(), f.id, key, req); err != nil || !result.Accepted {
		t.Fatal("same Start receipt must remain observable", result, err)
	}
	for range 3 {
		if _, err := w.Observe(context.Background(), f.id, 0); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("retries or observations dispatched another model call")
	}
}

func TestWorkspaceStopDrainsAcceptedPlannerThenPublishesCancelledReport(t *testing.T) {
	entered := make(chan struct{})
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if _, err := w.Start(context.Background(), f.id, "start", contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	<-entered
	if result, err := w.Stop(context.Background(), f.id, "stop"); err != nil || !result.Accepted {
		t.Fatal(result, err)
	}
	view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Cancelled || view.Document.Task.ReportRef == "" || calls.Load() != 1 || children.Load() != 0 || !view.StopRequested {
		t.Fatal(view.Document.Task, calls.Load(), children.Load())
	}
	for _, turn := range view.Document.PlannerTurns {
		if turn.Status != "interrupted" {
			t.Fatal("Stop did not preserve interrupted interaction", turn)
		}
	}
}

func TestWorkspaceQueuedGuidanceIsReadBeforeCompletedAnalysisCanSeal(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) == 1 {
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		}
		return plannerFinish(t, "Saved guidance considered"), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "recon"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("late-guidance"), Text: "Consider this before reporting"}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t)}
	if err := w.finishTaskReport(context.Background(), f.id); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("unread guidance should block sealing", err)
	}
	if err := w.runTask(context.Background(), f.id, workspacePlannerKey(f.id, "guidance")); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.State != contract.Partial || workspaceUnappliedMessages(&view.Document) || calls.Load() != 3 {
		t.Fatal("analysis completion bypassed queued guidance", view.Document, calls.Load())
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible {
		t.Fatal("guidance fixture silently completed without required Reporter", report, err)
	}
}

func TestWorkspaceWaitsForOwnedResourceWithoutInference(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	action, resource := uuid.NewString(), uuid.NewString()
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Actions[action] = contract.Action{ID: action, StepID: f.steps[0].ID, Kind: "campaign_start", Status: "running"}
	view.Document.Resources[resource] = contract.Resource{ID: resource, ActionID: action, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString(), Status: "running"}
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	var calls atomic.Int32
	planner := &Planner{service: f.service, options: PlannerOptions{DrainTimeout: time.Second}, model: func(context.Context, string, int) (RoleModel, error) {
		calls.Add(1)
		return RoleModel{}, contract.ErrRoleUnavailable
	}}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if err := w.kick(f.id, "observe-owned-run"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	current, _ := f.service.Get(context.Background(), f.id)
	if calls.Load() != 0 || current.Document.ReportSeal != nil || current.Document.Task.State != contract.Running {
		t.Fatal("waiting resource triggered model work or finalization", current.Document.Task, calls.Load())
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("resource-settled"), EntityID: resource, Status: "terminal"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("action-settled"), EntityID: action, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if calls.Load() != 0 {
		t.Fatal("metadata waiting used model calls", calls.Load())
	}
}

func TestWorkspaceNativeReporterChainAndQuestions(t *testing.T) {
	for _, outcome := range []string{"ready", "needs_input", "unavailable", "replan", "reporting_replan", "reporting_replan_last", "provider_version_drift"} {
		t.Run(outcome, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				switch calls.Add(1) {
				case 1:
					return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
				case 2:
					return plannerFinish(t, "Recon committed"), nil
				case 3:
					if outcome == "provider_version_drift" {
						view, _ := f.service.Get(context.Background(), f.id)
						plan := copyJSON(view.Document.Plans[len(view.Document.Plans)-1])
						plan.Version++
						for left, right := 0, len(plan.Steps)-1; left < right; left, right = left+1, right-1 {
							plan.Steps[left], plan.Steps[right] = plan.Steps[right], plan.Steps[left]
						}
						if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("concurrent-reporting-plan"), Plan: plan}); err != nil {
							return nil, err
						}
						return nil, diagnosticModelFailure("MODEL_REQUEST_REJECTED")
					}
					if strings.HasPrefix(outcome, "reporting_replan") {
						view, _ := f.service.Get(context.Background(), f.id)
						plan := copyJSON(view.Document.Plans[len(view.Document.Plans)-1])
						plan.Version++
						for left, right := 0, len(plan.Steps)-1; left < right; left, right = left+1, right-1 {
							plan.Steps[left], plan.Steps[right] = plan.Steps[right], plan.Steps[left]
						}
						// A trusted external mutation changes the accepted version;
						// the reporting model itself has no plan-writing capability.
						if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("external-reporting-replan"), Plan: plan}); err != nil {
							return nil, err
						}
						return plannerResponse(t, "get_task_context", map[string]any{}), nil
					}
					if outcome == "replan" {
						if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("report-new-analysis-guidance"), Text: "Inspect further scoped metadata before final reporting"}); err != nil {
							return nil, err
						}
						return plannerResponse(t, "get_task_context", map[string]any{}), nil
					}
					if outcome == "unavailable" {
						return nil, errors.New("fixture unavailable")
					}
					return plannerResponse(t, "get_task_context", map[string]any{"offset": 0, "limit": 8}), nil
				case 4:
					if outcome == "replan" {
						if !strings.HasPrefix(request.Messages[0].Content, "FFUUZZ Planner after Start:") || !nativePlannerPhaseContains(request, "Inspect further scoped metadata before final reporting") {
							return nil, errors.New("new guidance did not resume ordinary execution")
						}
						view, _ := f.service.Get(context.Background(), f.id)
						steps := []map[string]any{}
						for _, step := range view.Document.Plans[len(view.Document.Plans)-1].Steps {
							steps = append(steps, map[string]any{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": step.Input, "depends_on": step.DependsOn, "required": step.Required})
						}
						steps = append(steps, map[string]any{"id": plannerStepID(f.id, 1), "role": "recon", "objective": "Further scoped analysis requested by new user guidance", "input": f.steps[0].Input, "depends_on": []string{}, "required": true})
						return plannerResponse(t, "propose_plan", map[string]any{"version": 3, "constraints_ref": view.Document.Task.ApprovedConstraintsRef, "steps": steps}), nil
					}
					if strings.HasPrefix(outcome, "reporting_replan") {
						if !strings.HasPrefix(request.Messages[0].Content, "FFUUZZ Planner reporting handoff:") {
							return nil, errors.New("version drift did not refresh reporting purpose")
						}
						for _, message := range request.Messages {
							if message.Role == "assistant" || message.Role == "tool" {
								return nil, errors.New("new reporting version reused stale model history")
							}
						}
						view, _ := f.service.Get(context.Background(), f.id)
						for _, step := range view.Document.Steps {
							if step.Role == "reporter" {
								for _, tool := range request.Tools {
									if tool.Name == "delegate_role" && (!plannerBoundAccepts(t, tool.InputSchema, map[string]any{"plan_version": 3, "step_id": step.ID}) || plannerBoundAccepts(t, tool.InputSchema, map[string]any{"plan_version": 2, "step_id": step.ID})) {
										return nil, errors.New("new reporting version retained stale native enum")
									}
								}
								return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 3, "step_id": step.ID}), nil
							}
						}
						return nil, errors.New("report target missing after order-only replan")
					}
					view, _ := f.service.Get(context.Background(), f.id)
					for _, step := range view.Document.Steps {
						if step.Role == "reporter" {
							return plannerResponse(t, "delegate_role", map[string]any{"plan_version": view.Document.Task.PlanVersion, "step_id": step.ID}), nil
						}
					}
					t.Error("Reporter plan missing")
				case 5, 6:
					if outcome == "replan" {
						if !strings.HasPrefix(request.Messages[0].Content, "FFUUZZ Planner after Start:") {
							return nil, errors.New("pending analysis skipped ordinary execution")
						}
						return plannerFinish(t, "New required analysis remains pending"), nil
					}
				}
				if outcome == "replan" && calls.Load() >= 7 {
					if !strings.HasPrefix(request.Messages[0].Content, "FFUUZZ Planner reporting handoff:") {
						return nil, errors.New("fresh report source did not establish a new reporting purpose")
					}
					return nil, errors.New("fixture reporting unavailable")
				}
				return plannerFinish(t, "Reporter committed"), nil
			}))
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			if observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "recon"}); err != nil || observed.Status != "completed" {
				t.Fatal(observed, err)
			}
			if outcome == "reporting_replan_last" {
				planner.options.MaxSteps = 1
			}
			old, _ := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
			policy := strings.Replace(string(old.Content), `"recon":["inspect_inputs","get_endpoint_tree"]`, `"recon":["inspect_inputs","get_endpoint_tree"],"reporter":["get_task_report_input","get_step_result","get_finding_detail","get_finding_evidence"]`, 1)
			approved := addPolicy(t, f, policy)
			view, _ := f.service.Get(context.Background(), f.id)
			if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("report-permission"), ConstraintsRef: approved, Limits: view.Document.Task.Limits}); err != nil {
				t.Fatal(err)
			}
			host, _ := NewReporterHost(f.service)
			var reporterCalls atomic.Int32
			planner.roles.ports.Prepare = host.Prepare
			planner.roles.ports.Tools = host.Tools
			planner.roles.ports.ValidateResult = host.ValidateResult
			planner.roles.ports.Cleanup = host.Cleanup
			planner.roles.ports.Model = func(context.Context, string, int) (RoleModel, error) {
				return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
					if reporterCalls.Add(1) == 1 {
						return plannerResponse(t, "get_task_report_input", map[string]any{"limit": 1}), nil
					}
					roleOutcome := outcome
					if strings.HasPrefix(outcome, "reporting_replan") {
						roleOutcome = "ready"
					}
					result := contract.RoleResult{SchemaVersion: 1, Outcome: roleOutcome, Summary: "Saved task facts summarized", Data: factoryJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}}), Limitations: []string{}, Questions: []string{}}
					if outcome == "needs_input" {
						result.Questions = []string{"Which finding deserves manual review?"}
					}
					return factoryFinish(t, result), nil
				})}, nil
			}
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			var finishErr error
			if outcome == "replan" {
				finishErr = w.runTask(context.Background(), f.id, workspacePlannerKey(f.id, "report-replan"))
			} else {
				finishErr = w.finishTaskReport(context.Background(), f.id)
			}
			if finishErr != nil {
				t.Fatal(finishErr)
			}
			view, _ = f.service.Get(context.Background(), f.id)
			if outcome == "needs_input" {
				if view.Document.Task.State != contract.WaitingUser || unansweredQuestions(&view.Document) != 1 || view.Document.ReportSeal != nil || reporterCalls.Load() != 2 {
					t.Fatal("Reporter question was sealed or lost", view.Document, reporterCalls.Load())
				}
				return
			}
			expected := contract.Completed
			if outcome == "replan" || outcome == "unavailable" || outcome == "provider_version_drift" {
				expected = contract.Partial
			}
			if view.Document.Task.State != expected || view.Document.Task.ReportRef == "" {
				t.Fatal("report did not finalize", view.Document)
			}
			report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
			if err != nil || !report.ReporterRequired || report.Fallback != (outcome == "unavailable" || outcome == "replan" || outcome == "provider_version_drift") || report.CompletionEligible != (expected == contract.Completed) {
				t.Fatal(report, err)
			}
			if outcome == "ready" && (reporterCalls.Load() != 2 || calls.Load() != 5 || report.ReportingStatus != "completed") {
				t.Fatal(report, reporterCalls.Load(), calls.Load())
			}
			if outcome == "replan" && (calls.Load() != 7 || workspaceUnappliedMessages(&view.Document) || report.FactsSHA256 != reportFactsSHA(view.Document)) {
				t.Fatal("reporting drift did not resume bounded orchestration with fresh facts", calls.Load(), report)
			}
			if strings.HasPrefix(outcome, "reporting_replan") {
				wantCalls := int32(5)
				if outcome == "reporting_replan_last" {
					wantCalls = 4
				}
				if calls.Load() != wantCalls || reporterCalls.Load() != 2 || view.Document.Task.PlanVersion != 3 || view.Document.Task.Usage.Replans != 2 || view.Document.Task.Usage.ChildLaunches != 2 || report.FactsSHA256 != reportFactsSHA(view.Document) {
					t.Fatal("accepted version change did not refresh exact reporting context with existing budgets", calls.Load(), reporterCalls.Load(), view.Document.Task)
				}
			}
			if outcome == "provider_version_drift" && (calls.Load() != 3 || reporterCalls.Load() != 0 || view.Document.Task.PlanVersion != 3) {
				t.Fatal("provider failure was retried after unrelated accepted version growth", calls.Load(), reporterCalls.Load(), view.Document.Task.PlanVersion)
			}
			raw, _ := json.Marshal(report)
			if strings.Contains(string(raw), `"claim_id"`) || strings.Contains(string(raw), `"request_key"`) {
				t.Fatal("execution authority escaped report")
			}
		})
	}
}
