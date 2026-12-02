package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func continuationFixture(t *testing.T, descendants bool) (fixture, string) {
	t.Helper()
	f, _ := selectedPlannerFixture(t)
	if !descendants {
		f.steps = f.steps[:1]
	} else {
		f.steps = append(f.steps, contract.Step{ID: plannerStepID(f.id, 2), Role: "triage", Objective: "Review the exact completed run", Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: f.steps[1].ID}}}), DependsOn: []string{f.steps[1].ID}, Required: true})
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("continuation-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("continuation-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("continuation-child"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	return f, d.EntityID
}

func continuationAsk(t *testing.T, f fixture, delegation string) {
	t.Helper()
	result := reportServiceReconResult(t)
	result.Outcome = "needs_input"
	result.Questions = []string{"Which selected operation should be inspected?"}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("continuation-question-" + delegation), DelegationID: delegation, Status: "needs_input", Result: result}); err != nil {
		t.Fatal(err)
	}
}

func continuationAnswer(t *testing.T, f fixture, delegation string) ContinueStepRequest {
	t.Helper()
	view, _ := f.service.Get(context.Background(), f.id)
	answers := []string{}
	for _, q := range view.Document.Messages {
		if q.Kind == "question" && q.OriginDelegationID == delegation {
			r, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("continuation-answer-" + q.ID), QuestionID: q.ID, Text: "Inspect the first selected operation; keep the approved scope."})
			if err != nil {
				t.Fatal(err)
			}
			answers = append(answers, r.EntityID)
		}
	}
	return ContinueStepRequest{Command: f.cmd("continue-explicit-" + delegation), StepID: f.steps[0].ID, DelegationID: delegation, AnswerIDs: answers}
}

func TestContinueStepClonesPendingGraphAndPreservesHistoryAndBudgets(t *testing.T) {
	f, delegation := continuationFixture(t, true)
	continuationAsk(t, f, delegation)
	before, _ := f.service.Get(context.Background(), f.id)
	req := continuationAnswer(t, f, delegation)
	answered, _ := f.service.Get(context.Background(), f.id)
	if answered.Document.Task.State != contract.WaitingUser || !workspaceUnappliedMessages(&answered.Document) {
		t.Fatal("answer resumed work or lost its unapplied status")
	}
	r, err := f.service.ContinueStep(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.State != contract.Running || view.Document.Task.GoalVersion != before.Document.Task.GoalVersion || !reflect.DeepEqual(view.Document.Task.Limits, before.Document.Task.Limits) || !view.Document.Task.DeadlineAt.Equal(before.Document.Task.DeadlineAt) || view.Document.Task.Usage.ChildLaunches != 1 || view.Document.Task.Usage.Replans != 1 {
		t.Fatal("continuation changed task approval/budgets", view.Document.Task)
	}
	if len(view.Document.Continuations) != 1 || len(view.Document.Steps) != 6 || len(view.Document.Plans) != 2 {
		t.Fatal("pending graph did not clone atomically")
	}
	var record contract.StepContinuation
	for _, c := range view.Document.Continuations {
		record = c
	}
	if r.EntityID != record.Replacements[f.steps[0].ID] || !continuationRecordValid(&view.Document, record) {
		t.Fatal("invalid persisted continuation")
	}
	for _, old := range f.steps {
		if !reflect.DeepEqual(view.Document.Steps[old.ID], answered.Document.Steps[old.ID]) {
			t.Fatal("historical step changed", old.ID)
		}
		if !stepContinued(&view.Document, old.ID) || continuationCovered(&view.Document, old.ID) {
			t.Fatal("link waived an unfinished obligation")
		}
		if _, ok := view.Document.Steps[record.Replacements[old.ID]]; !ok {
			t.Fatal("missing successor")
		}
	}
	if !reflect.DeepEqual(view.Document.Delegations[delegation], answered.Document.Delegations[delegation]) {
		t.Fatal("original result/claim changed")
	}
	newRecon := record.Replacements[f.steps[0].ID]
	newFuzzer := record.Replacements[f.steps[1].ID]
	newTriage := record.Replacements[f.steps[2].ID]
	if !slices.Equal(view.Document.Steps[newFuzzer].DependsOn, []string{newRecon}) || !slices.Equal(view.Document.Steps[newTriage].DependsOn, []string{newFuzzer}) {
		t.Fatal("descendant dependencies were not rebound")
	}
	if _, err := f.service.ResolveStepInput(context.Background(), f.id, 2, newFuzzer); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("future result resolved before successor completion", err)
	}
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("successor-child"), PlanVersion: 2, StepID: newRecon})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("successor-ready"), DelegationID: d.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	resolved, err := f.service.ResolveStepInput(context.Background(), f.id, 2, newFuzzer)
	if err != nil || len(resolved.Sources) != 1 || resolved.Sources[0].ID != d.EntityID {
		t.Fatal("literal successor result did not resolve", resolved, err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if !continuationCovered(&view.Document, f.steps[0].ID) || continuationCovered(&view.Document, f.steps[1].ID) {
		t.Fatal("coverage did not follow actual typed ready leaf")
	}
	if _, _, err := rolePreparation(view, DelegateRoleRequest{TaskID: f.id, PlanVersion: 2, StepID: f.steps[1].ID}, f.service.epoch); err == nil {
		t.Fatal("historical pending descendant became executable")
	}
}

func TestContinueStepRetriesDoNotCreateAnotherPlanOrBranch(t *testing.T) {
	f, d := continuationFixture(t, false)
	continuationAsk(t, f, d)
	req := continuationAnswer(t, f, d)
	first, err := f.service.ContinueStep(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.service.ContinueStep(context.Background(), req)
	if err != nil || again != first {
		t.Fatal("same-key retry changed receipt", again, err)
	}
	req.Command = f.cmd("another-continue-key")
	observed, err := f.service.ContinueStep(context.Background(), req)
	if err != nil || observed.EntityID != first.EntityID {
		t.Fatal("new-key retry changed successor", observed, err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.Continuations) != 1 || len(view.Document.Plans) != 2 || view.Document.Task.Usage.Replans != 1 || view.Document.Task.Usage.ChildLaunches != 1 {
		t.Fatal("retry spent execution/plan capacity")
	}
}

func TestContinueStepRejectsUnansweredForeignUnknownStoppedAndExhausted(t *testing.T) {
	for _, fault := range []string{"unanswered", "foreign_delegation", "wrong_answer", "stale", "unknown_work", "plan_limit", "step_limit", "stopped", "legacy_origin"} {
		t.Run(fault, func(t *testing.T) {
			f, d := continuationFixture(t, false)
			continuationAsk(t, f, d)
			req := ContinueStepRequest{Command: f.cmd("continue-rejected"), StepID: f.steps[0].ID, DelegationID: d, AnswerIDs: []string{uuid.NewString()}}
			if fault != "unanswered" {
				req = continuationAnswer(t, f, d)
			}
			switch fault {
			case "foreign_delegation":
				req.DelegationID = uuid.NewString()
			case "wrong_answer":
				req.AnswerIDs = []string{uuid.NewString()}
			case "stale":
				req.ExpectedRevision--
			case "unknown_work", "plan_limit", "step_limit", "legacy_origin":
				f.store.mu.Lock()
				v := f.store.docs[f.id]
				switch fault {
				case "unknown_work":
					id := uuid.NewString()
					v.Document.Actions[id] = contract.Action{ID: id, StepID: f.steps[0].ID, Kind: "campaign_create", Status: "unknown"}
				case "plan_limit":
					v.Document.Task.Usage.Replans = v.Document.Task.Limits.Replans
				case "step_limit":
					for len(v.Document.Steps) < contract.MaxSteps {
						id := uuid.NewString()
						copy := f.steps[0]
						copy.ID = id
						v.Document.Steps[id] = copy
					}
				case "legacy_origin":
					for i := range v.Document.Messages {
						v.Document.Messages[i].OriginDelegationID = ""
					}
				}
				f.store.docs[f.id] = v
				f.store.mu.Unlock()
			case "stopped":
				if _, err := f.service.Stop(context.Background(), f.cmd("stop-before-continue")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.service.ContinueStep(context.Background(), req); err == nil {
				t.Fatal("invalid continuation was admitted")
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if len(view.Document.Continuations) != 0 || len(view.Document.Plans) != 1 || view.Document.Task.Usage.ChildLaunches != 1 {
				t.Fatal("failed continuation changed accepted work")
			}
		})
	}
}

func TestContinueStepPriorEffectsNeedExplicitAcknowledgement(t *testing.T) {
	f, d := continuationFixture(t, false)
	a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("known-effect"), StepID: f.steps[0].ID, Kind: "campaign_create"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("known-effect-settled"), EntityID: a.EntityID, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	continuationAsk(t, f, d)
	req := continuationAnswer(t, f, d)
	if _, err := f.service.ContinueStep(context.Background(), req); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("previous effect accepted without acknowledgement", err)
	}
	req.AcknowledgePreviousEffects = true
	if _, err := f.service.ContinueStep(context.Background(), req); err != nil {
		t.Fatal("known settled effect blocked explicit continuation", err)
	}
}

func TestWorkspaceRequiredQuestionWaitsThenNativeContinuationCompletes(t *testing.T) {
	var f fixture
	var plannerCalls, questionCalls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		plannerCalls.Add(1)
		for i := len(request.Messages) - 1; i >= 0; i-- {
			if request.Messages[i].Role == "user" {
				var boundary struct {
					Execution *plannerExecutionContext `json:"execution_context"`
				}
				if json.Unmarshal([]byte(request.Messages[i].Content), &boundary) == nil && boundary.Execution != nil {
					if len(boundary.Execution.CandidateSteps) > 0 {
						return plannerResponse(t, "delegate_role", map[string]any{"plan_version": boundary.Execution.CurrentPlanVersion, "step_id": boundary.Execution.CandidateSteps[0].ID}), nil
					}
					return plannerFinish(t, "The accepted analysis result is committed."), nil
				}
			}
		}
		return nil, contract.ErrInvalid
	}))
	// Configure a real Reporter before Start; the positive case must complete
	// through saved advisory work, not merely the factual fallback.
	oldPolicy, _ := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	policy := strings.Replace(string(oldPolicy.Content), `"recon":["inspect_inputs","get_endpoint_tree"]`, `"recon":["inspect_inputs","get_endpoint_tree"],"reporter":["get_task_report_input","get_step_result","get_finding_detail","get_finding_evidence"]`, 1)
	f.constraints = addPolicy(t, f, policy)
	planned, _ := parsePlanStepInput(f.steps[0])
	oldSnapshot, _ := f.service.GetSnapshot(context.Background(), f.id, planned.InputSources[0].ID)
	var manifest recon.Manifest
	if json.Unmarshal(oldSnapshot.Content, &manifest) != nil {
		t.Fatal("invalid native fixture manifest")
	}
	manifest.ConstraintsRef = f.constraints
	snapshotID := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: snapshotID, TaskID: f.id, Kind: "input", Content: factoryJSON(t, manifest), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("continuation-report-selection"), InputRefs: []string{snapshotID}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshotID}}})
	reporter, err := NewReporterHost(f.service)
	if err != nil {
		t.Fatal(err)
	}
	basePorts := planner.roles.ports
	planner.roles.ports.Prepare = func(ctx context.Context, p RolePreparation) (roles.RoleInput, error) {
		if p.Step.Role == "reporter" {
			return reporter.Prepare(ctx, p)
		}
		return basePorts.Prepare(ctx, p)
	}
	planner.roles.ports.Tools = func(ctx context.Context, b RoleBinding) ([]tools.Tool, error) {
		if b.RoleID == "reporter" {
			return reporter.Tools(ctx, b)
		}
		return basePorts.Tools(ctx, b)
	}
	planner.roles.ports.ValidateResult = func(ctx context.Context, b RoleBinding, r *contract.RoleResult) error {
		if b.RoleID == "reporter" {
			return reporter.ValidateResult(ctx, b, r)
		}
		return basePorts.ValidateResult(ctx, b, r)
	}
	planner.roles.ports.Cleanup = func(ctx context.Context, b RoleBinding) error {
		if b.RoleID == "reporter" {
			return reporter.Cleanup(ctx, b)
		}
		return basePorts.Cleanup(ctx, b)
	}
	baseModel := planner.roles.ports.Model
	planner.roles.ports.Model = func(ctx context.Context, task string, contextTokens int) (RoleModel, error) {
		base, err := baseModel(ctx, task, contextTokens)
		if err != nil {
			return base, err
		}
		baseCaller := base.Caller
		reportCalls := 0
		base.Caller = factoryCaller(func(call context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
			var input roles.Input
			for _, m := range request.Messages {
				start, end := strings.IndexByte(m.Content, '{'), strings.LastIndexByte(m.Content, '}')
				if m.Role == "user" && start >= 0 && end >= start && json.Unmarshal([]byte(m.Content[start:end+1]), &input) == nil && (input.RoleID == "recon" || input.RoleID == "reporter") {
					break
				}
			}
			if input.RoleID == "reporter" {
				reportCalls++
				if reportCalls == 1 {
					return plannerResponse(t, "get_task_report_input", map[string]any{}), nil
				}
				candidate := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "The continued task source and its historical question were reviewed.", Data: factoryJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}}), Limitations: []string{}, Questions: []string{}}
				return factoryFinish(t, candidate), nil
			}
			if input.StepID == f.steps[0].ID {
				questionCalls.Add(1)
				candidate := reportServiceReconResult(t)
				candidate.Outcome = "needs_input"
				candidate.Questions = []string{"Which selected operation should be inspected?"}
				return factoryFinish(t, *candidate), nil
			}
			if input.Continuation == nil || len(input.Continuation.Clarifications) != 1 || input.Continuation.Clarifications[0].Answer != "Inspect the saved operation without changing scope." {
				return nil, errors.New("fresh native child lost exact user clarification")
			}
			return baseCaller.Call(call, request)
		})
		return base, nil
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("question-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	view, _ := f.service.Get(context.Background(), f.id)
	if _, err := w.Start(context.Background(), f.id, uuid.NewString(), contract.AutopilotStartRequest{ExpectedRevision: view.Document.Task.Revision, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool {
		return v.Document.Task.State == contract.WaitingUser && !workspacePlannerActive(&v.Document)
	})
	deadline := time.Now().Add(time.Second)
	for {
		if err := f.service.reportQuiescent(context.Background(), &view.Document); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("question collector did not drain")
		}
		time.Sleep(time.Millisecond)
		view, _ = f.service.Get(context.Background(), f.id)
	}
	d, _ := findDelegation(&view.Document, f.steps[0].ID)
	question := view.Document.Messages[0]
	calls := plannerCalls.Load()
	answered, err := w.Answer(context.Background(), f.id, uuid.NewString(), contract.AutopilotAnswerRequest{ExpectedRevision: view.Document.Task.Revision, QuestionID: question.ID, Text: "Inspect the saved operation without changing scope."})
	if err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if view.Document.Task.State != contract.WaitingUser || plannerCalls.Load() != calls || questionCalls.Load() != 1 || !workspaceUnappliedMessages(&view.Document) {
		t.Fatal("answer implicitly resumed the accepted role")
	}
	result, err := w.Continue(context.Background(), f.id, f.steps[0].ID, uuid.NewString(), contract.AutopilotContinueRequest{ExpectedRevision: view.Document.Task.Revision, DelegationID: d.ID, AnswerIDs: []string{answered.Receipt.EntityID}})
	if err != nil {
		t.Fatal(err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Completed || view.Document.Steps[f.steps[0].ID].Status != "needs_input" || view.Document.Steps[result.Receipt.EntityID].Status != "completed" || view.Document.Task.GoalVersion != 1 || workspaceUnappliedMessages(&view.Document) {
		t.Fatal("native continuation did not satisfy the original obligation", view.Document.Task, view.Document.Steps)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || report.Fallback || report.ReportingStatus != "completed" {
		t.Fatal("continuation did not retain a real Reporter result", report, err)
	}
}
