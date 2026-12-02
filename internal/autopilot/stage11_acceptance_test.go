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

// These scenarios cross the public application boundary, the native SDK and
// deterministic report publication. Transport/SQL acceptance is kept in cli.
func TestStage11WorkspaceModelFailureCannotCompleteRequiredGoal(t *testing.T) {
	for _, failure := range []string{"planner_backend", "planner_malformed", "child_backend", "child_malformed", "erase_failed_obligation"} {
		t.Run(failure, func(t *testing.T) {
			var f fixture
			var plannerCalls, childCalls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				for _, message := range request.Messages {
					if strings.Contains(message.Content, "PRIVATE_STAGE11_FAILURE") {
						t.Error("a private backend/result diagnostic reached the next model decision")
					}
				}
				call := plannerCalls.Add(1)
				if failure == "planner_backend" {
					return nil, errors.New("PRIVATE_STAGE11_FAILURE")
				}
				if failure == "planner_malformed" {
					return plannerResponse(t, "finish", map[string]any{"answer": 42}), nil
				}
				if call == 1 {
					return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
				}
				if failure == "erase_failed_obligation" && call == 2 {
					replacement := f.steps[0]
					replacement.ID = plannerStepID(f.id, 1)
					replacement.Objective = "Replace the failed required obligation with optional work"
					replacement.Required = false
					return plannerResponse(t, "propose_plan", map[string]any{"version": 2, "constraints_ref": f.constraints, "steps": []contract.Step{replacement}}), nil
				}
				return plannerFinish(t, "The model claims the goal is complete"), nil
			}))
			planner.roles.ports.Model = func(context.Context, string, int) (RoleModel, error) {
				return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
					childCalls.Add(1)
					if failure != "child_malformed" {
						return nil, errors.New("PRIVATE_STAGE11_FAILURE")
					}
					return factoryFinish(t, contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Claimed success", Data: json.RawMessage(`{"PRIVATE_STAGE11_FAILURE":true}`), Limitations: []string{}, Questions: []string{}}), nil
				})}, nil
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			key := uuid.NewString()
			request := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
			accepted, err := w.Start(context.Background(), f.id, key, request)
			if err != nil || !accepted.Accepted || accepted.Receipt == nil {
				t.Fatal(accepted, err)
			}
			view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			step := view.Document.Steps[f.steps[0].ID]
			if view.Document.Task.State != contract.Partial || !step.Required || step.Status == "completed" || view.Document.Task.PlanVersion != 1 || len(view.Document.GoalRevisions) != 0 {
				t.Fatal("model failure or goal erasure completed required work", view.Document)
			}
			report, err := w.Report(context.Background(), f.id, view.Document.Task.ReportRef)
			if err != nil || !report.Fallback || report.CompletionEligible || len(report.PendingSteps) != 1 || report.PendingSteps[0].Ref != step.ID || !report.PendingSteps[0].Required {
				t.Fatal("factual fallback lost the failed goal obligation", report, err)
			}
			beforePlanner, beforeChild := plannerCalls.Load(), childCalls.Load()
			for range 3 {
				repeated, err := w.Start(context.Background(), f.id, key, request)
				if err != nil || repeated.Receipt == nil || *repeated.Receipt != *accepted.Receipt {
					t.Fatal("the original Start receipt did not survive failure", repeated, err)
				}
				observation, err := w.Observe(context.Background(), f.id, 0)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(observation)
				if strings.Contains(string(raw), "PRIVATE_STAGE11_FAILURE") {
					t.Fatal("private failure diagnostic escaped the public snapshot", string(raw))
				}
			}
			raw, err := w.Export(context.Background(), f.id, view.Document.Task.ReportRef)
			if err != nil || strings.Contains(string(raw), "PRIVATE_STAGE11_FAILURE") || plannerCalls.Load() != beforePlanner || childCalls.Load() != beforeChild {
				t.Fatal("observing/exporting a failed task leaked diagnostics or repeated work", err, plannerCalls.Load(), childCalls.Load())
			}
			if beforePlanner > 3 || beforeChild > 1 {
				t.Fatal("failure caused hidden model polling or child retry", beforePlanner, beforeChild)
			}
		})
	}
}

func TestStage11WorkspaceChildAndReplanBudgetsPreservePartialFacts(t *testing.T) {
	for _, budget := range []string{"children", "replans"} {
		t.Run(budget, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				call := calls.Add(1)
				if budget == "replans" && call == 1 {
					return plannerResponse(t, "propose_plan", plannerAdditionalWorkArguments(f)), nil
				}
				if budget == "children" && call <= 2 {
					return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[call-1].ID}), nil
				}
				return plannerFinish(t, "No more work can be admitted within the approved budget"), nil
			}))
			if budget == "children" {
				second := f.steps[0]
				second.ID, second.Objective = plannerStepID(f.id, 1), "Inspect a second required aspect of selected immutable inputs"
				second.DependsOn = []string{f.steps[0].ID}
				f.steps = append(f.steps, second)
			}
			// The fixture chooses user-approved limits before Start; all budget
			// admission, SDK dispatch and reporting then use production methods.
			f.store.mu.Lock()
			view := f.store.docs[f.id]
			view.Document.Task.Limits.ChildLaunches = 1
			view.Document.Task.Limits.Replans = 0
			f.store.docs[f.id] = view
			f.store.mu.Unlock()
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			request := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
			if accepted, err := w.Start(context.Background(), f.id, uuid.NewString(), request); err != nil || !accepted.Accepted {
				t.Fatal(accepted, err)
			}
			finished := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			report, err := w.Report(context.Background(), f.id, finished.Document.Task.ReportRef)
			if err != nil || finished.Document.Task.State != contract.Partial || report.CompletionEligible || !report.Fallback || len(report.PendingSteps) != 1 || finished.Document.Task.PlanVersion != 1 || report.Accounting.Replans != 0 {
				t.Fatal("an exhausted metadata budget erased unfinished obligations", report, finished.Document.Task, err)
			}
			if budget == "children" {
				if childCalls.Load() != 2 || report.Accounting.ChildLaunches != 1 || finished.Document.Steps[f.steps[0].ID].Status != "completed" || finished.Document.Steps[f.steps[1].ID].Status != "pending" {
					t.Fatal("child cap repeated or lost admitted work", childCalls.Load(), report, finished.Document.Steps)
				}
			} else if childCalls.Load() != 0 || report.Accounting.ChildLaunches != 0 || calls.Load() != 2 {
				t.Fatal("replan denial dispatched child work", childCalls.Load(), report, calls.Load())
			}
		})
	}
}

func TestStage11WorkspaceStopDuringChildPreparationWaitsForActualExit(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
	}))
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	prepare := planner.roles.ports.Prepare
	planner.roles.ports.Prepare = func(ctx context.Context, preparation RolePreparation) (roles.RoleInput, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		// Model a cancellation-aware adapter which still has a real cleanup
		// tail. An observer disappearing is not proof that this tail exited.
		<-release
		return prepare(ctx, preparation)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if _, err := w.Start(context.Background(), f.id, "start", contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	factoryRaceReceive(t, entered)
	if accepted, err := w.Stop(context.Background(), f.id, "stop"); err != nil || !accepted.Accepted {
		t.Fatal(accepted, err)
	}
	factoryRaceReceive(t, cancelled)
	view := workspaceAwait(t, f, func(v *contract.View) bool { return !workspacePlannerActive(&v.Document) })
	if err := f.service.reportQuiescent(context.Background(), &view.Document); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("a still-owned preparation tail was treated as quiescent", err)
	}
	if view.Document.ReportSeal != nil || view.Document.Task.State.Terminal() || childCalls.Load() != 0 {
		t.Fatal("Stop claimed actual cleanup before preparation exited", view.Document, childCalls.Load())
	}
	releaseOnce.Do(func() { close(release) })
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Cancelled || !view.StopRequested || view.Document.Task.ReportRef == "" || len(view.Document.Delegations) != 0 || view.Document.Task.Usage.ChildLaunches != 0 || childCalls.Load() != 0 || calls.Load() != 1 {
		t.Fatal("late prepared input escaped Stop or lost the cancellation report", view.Document, calls.Load(), childCalls.Load())
	}
}

type stage11PlannerCompletionTailStore struct {
	*memoryStore
	entered chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func (s *stage11PlannerCompletionTailStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	receipt, err := s.memoryStore.Save(ctx, write)
	if err == nil && write.Receipt.Kind == "planner_completed" && s.once.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}
	return receipt, err
}

func TestStage11WorkspaceReportWaitsForTerminalPlannerCollectorExit(t *testing.T) {
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "The decision is durably terminal before this collector exits"), nil
	}))
	store := &stage11PlannerCompletionTailStore{memoryStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.service.store = store
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(store.release) }) })
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if _, err := w.Start(context.Background(), f.id, "start", contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	factoryRaceReceive(t, store.entered)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || workspacePlannerActive(&view.Document) {
		t.Fatal("test did not expose the durable-terminal/collector-tail boundary", view, err)
	}
	if err := f.service.reportQuiescent(context.Background(), &view.Document); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("a persisted terminal turn hid its still-owned collector", err)
	}
	if view.Document.ReportSeal != nil || view.Document.Task.State.Terminal() {
		t.Fatal("report finalized before the Planner collector exited", view.Document)
	}
	releaseOnce.Do(func() { close(store.release) })
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Partial || view.Document.Task.ReportRef == "" || calls.Load() != 1 {
		t.Fatal("collector cleanup caused a new decision or lost fallback", view.Document.Task, calls.Load())
	}
}

func TestStage11ReportCollectorFenceOnlyAppliesToItsTask(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	otherTask := uuid.NewString()
	f.service.mu.Lock()
	f.service.plannerRuns[otherTask] = &plannerRun{}
	f.service.roleRuns[otherTask+"/"+uuid.NewString()] = &roleRun{}
	f.service.mu.Unlock()
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.reportQuiescent(context.Background(), &view.Document); err != nil {
		t.Fatal("another task's collector blocked a quiescent task", err)
	}
	if source := reportServiceCapture(t, f, reportServiceEmptyPorts(t)); source.ID == "" {
		t.Fatal("another task's collector prevented source capture")
	}
}

func TestStage11WorkspaceUnknownOwnedWorkPreventsReportingAndObserverReplay(t *testing.T) {
	f := foundation(t, true, 1)
	delegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegation"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	action, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("effect"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	resource, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("owned-run"), ActionID: action.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("unknown-run"), EntityID: resource.EntityID, Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("unknown-effect"), EntityID: action.EntityID, Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("failed-owner"), DelegationID: delegation.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	planner := &Planner{service: f.service, model: func(context.Context, string, int) (RoleModel, error) {
		calls.Add(1)
		return RoleModel{}, contract.ErrRoleUnavailable
	}}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := w.runTask(ctx, f.id, "observe-unknown-run"); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("unknown external outcome did not fence orchestration", err)
	}
	for range 3 {
		observation, err := w.Observe(context.Background(), f.id, 0)
		if err != nil || observation.Snapshot.Task.ReportRef != "" || observation.Snapshot.Task.State.Terminal() || calls.Load() != 0 {
			t.Fatal("reading uncertainty finalized or repeated owned work", observation, calls.Load(), err)
		}
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.ReportSeal != nil || view.Document.Actions[action.EntityID].Status != "unknown" || view.Document.Resources[resource.EntityID].Status != "unknown" {
		t.Fatal("unknown owned identities were erased or sealed", view.Document)
	}
}

func stage11FillWorkspaceRunners(w *Workspace) string {
	w.runnerMu.Lock()
	defer w.runnerMu.Unlock()
	first := ""
	for len(w.runners) < 128 {
		id := uuid.NewString()
		w.runners[id] = &workspaceRun{done: make(chan struct{})}
		if first == "" {
			first = id
		}
	}
	return first
}

func stage11ReleaseWorkspaceSlot(w *Workspace, id string) {
	w.runnerMu.Lock()
	delete(w.runners, id)
	w.runnerMu.Unlock()
}

func TestStage11WorkspaceOverloadRetainsStartReceiptForSameCommandRetry(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) == 1 {
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		}
		return plannerFinish(t, "The accepted command ran once after capacity became available"), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	slot := stage11FillWorkspaceRunners(w)
	key := uuid.NewString()
	request := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	first, err := w.Start(context.Background(), f.id, key, request)
	if !errors.Is(err, contract.ErrInterrupted) || errors.Is(err, contract.ErrLimit) || !first.Accepted || first.Receipt == nil {
		t.Fatal("a committed Start looked rejected or silently scheduled", first, err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || view.Document.Task.State != contract.Running || len(view.Document.PlannerTurns) != 0 || calls.Load() != 0 || childCalls.Load() != 0 {
		t.Fatal("runner overload erased durable acceptance or launched unowned work", view, calls.Load(), childCalls.Load(), err)
	}
	// Observation cannot repair a missing command wakeup or generate effects.
	if _, err := w.Observe(context.Background(), f.id, first.Receipt.Seq); err != nil || calls.Load() != 0 {
		t.Fatal("observing scheduling uncertainty repeated Start", err, calls.Load())
	}
	stage11ReleaseWorkspaceSlot(w, slot)
	retried, err := w.Start(context.Background(), f.id, key, request)
	if err != nil || retried.Receipt == nil || *retried.Receipt != *first.Receipt {
		t.Fatal("same frozen command could not resume its accepted wakeup", retried, err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Partial || len(view.Document.Delegations) != 1 || view.Document.Task.Usage.ChildLaunches != 1 || calls.Load() != 2 || childCalls.Load() != 2 {
		t.Fatal("retry repeated accepted work or lost its final report", view.Document, calls.Load(), childCalls.Load())
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible {
		t.Fatal("overload recovery silently completed without required Reporter", report, err)
	}
}

func TestStage11WorkspaceOverloadRetainsGuidanceAndAnswerWithoutDuplicatingHistory(t *testing.T) {
	for _, kind := range []string{"message", "answer"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "The saved user guidance was considered once"), nil
			}))
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			questionID := ""
			if kind == "answer" {
				question, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd("question"), Text: "Which selected operation should the task consider?"})
				if err != nil {
					t.Fatal(err)
				}
				questionID = question.EntityID
			}
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			slot := stage11FillWorkspaceRunners(w)
			key, revision := uuid.NewString(), f.cmd("revision").ExpectedRevision
			invoke := func() (contract.AutopilotCommandResult, error) {
				if kind == "answer" {
					return w.Answer(context.Background(), f.id, key, contract.AutopilotAnswerRequest{ExpectedRevision: revision, QuestionID: questionID, Text: "Use the selected input"})
				}
				return w.Message(context.Background(), f.id, key, contract.AutopilotMessageRequest{ExpectedRevision: revision, Text: "Use the selected input"})
			}
			first, err := invoke()
			if !errors.Is(err, contract.ErrInterrupted) || errors.Is(err, contract.ErrLimit) || !first.Accepted || first.Receipt == nil {
				t.Fatal("durable user guidance looked rejected or silently scheduled", first, err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			wantMessages := 1
			if kind == "answer" {
				wantMessages = 2
			}
			if len(view.Document.Messages) != wantMessages || !workspaceUnappliedMessages(&view.Document) || calls.Load() != 0 {
				t.Fatal("uncertain scheduling erased or prematurely applied saved guidance", view.Document.Messages, calls.Load())
			}
			stage11ReleaseWorkspaceSlot(w, slot)
			retried, err := invoke()
			if err != nil || retried.Receipt == nil || *retried.Receipt != *first.Receipt {
				t.Fatal("same frozen guidance command did not recover", retried, err)
			}
			view = workspaceAwait(t, f, func(v *contract.View) bool {
				w.runnerMu.Lock()
				active := w.runners[f.id] != nil
				w.runnerMu.Unlock()
				return !active && !workspacePlannerActive(&v.Document) && !workspaceUnappliedMessages(&v.Document)
			})
			if len(view.Document.Messages) != wantMessages || calls.Load() != 1 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("guidance retry duplicated history or implicitly started execution", view.Document, calls.Load())
			}
			stage11FillWorkspaceRunners(w)
			if repeated, err := invoke(); err != nil || repeated.Receipt == nil || *repeated.Receipt != *first.Receipt || calls.Load() != 1 {
				t.Fatal("already applied guidance needed another runner or inference", repeated, err, calls.Load())
			}
		})
	}
}

func TestStage11WorkspaceOverloadKeepsStopLatchAndOriginalReceipt(t *testing.T) {
	var calls atomic.Int32
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "Stopped task must never invoke this model"), nil
	}))
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	slot := stage11FillWorkspaceRunners(w)
	key := uuid.NewString()
	first, err := w.Stop(context.Background(), f.id, key)
	if !errors.Is(err, contract.ErrInterrupted) || errors.Is(err, contract.ErrLimit) || !first.Accepted || !first.Journaled || first.Receipt == nil {
		t.Fatal("accepted Stop latch was hidden by reporting overload", first, err)
	}
	view, err := w.Get(context.Background(), f.id)
	if err != nil || !view.StopRequested || view.Task.State != contract.Stopping || calls.Load() != 0 || childCalls.Load() != 0 {
		t.Fatal("overload lost Stop or admitted model work", view, calls.Load(), childCalls.Load(), err)
	}
	stage11ReleaseWorkspaceSlot(w, slot)
	retried, err := w.Stop(context.Background(), f.id, key)
	if err != nil || retried.Receipt == nil || *retried.Receipt != *first.Receipt {
		t.Fatal("the original Stop command did not repair reporting", retried, err)
	}
	finished := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if finished.Document.Task.State != contract.Cancelled || !finished.StopRequested || finished.Document.Task.ReportRef == "" || calls.Load() != 0 || childCalls.Load() != 0 {
		t.Fatal("Stop repair changed acceptance or dispatched new work", finished.Document, calls.Load(), childCalls.Load())
	}
}
