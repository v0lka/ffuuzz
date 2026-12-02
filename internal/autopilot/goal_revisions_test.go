package autopilot

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

func TestOnlyExplicitUserRevisionCanReleaseFailedRequiredStep(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("fail"), DelegationID: d.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	replacement := f.steps[0]
	replacement.ID = uuid.NewString()
	replacement.Objective = "Inspect the reduced scope"
	plan := contract.Plan{Version: 2, ConstraintsRef: f.constraints, Steps: []contract.Step{replacement}}
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("erase-required"), Plan: plan}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	before, _ := f.service.Get(context.Background(), f.id)
	req := ReviseGoalRequest{Command: f.cmd("revise"), Goal: "Inspect the reduced selected scope", Reason: "The user excluded the unavailable source", SupersededRequiredStepIDs: []string{f.steps[0].ID}}
	receipt, err := f.service.ReviseGoal(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := f.service.ReviseGoal(context.Background(), req)
	if err != nil || repeated != receipt {
		t.Fatal(repeated, err)
	}
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("replacement-plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	after, _ := f.service.Get(context.Background(), f.id)
	old := after.Document.Steps[f.steps[0].ID]
	if !old.Required || old.Status != "failed" || after.Document.Delegations[d.EntityID].Status != "failed" || len(after.Document.GoalRevisions) != 1 || after.Document.GoalRevisions[0].PreviousGoal != before.Document.Task.Goal {
		t.Fatal("revision rewrote required history", after.Document)
	}
	if !after.Document.Task.DeadlineAt.Equal(before.Document.Task.DeadlineAt) || after.Document.Task.BackendID != before.Document.Task.BackendID || after.Document.Task.Usage.ChildLaunches != before.Document.Task.Usage.ChildLaunches || after.Document.Task.Usage.Replans != before.Document.Task.Usage.Replans+1 {
		t.Fatal("goal revision reset execution identity or budgets")
	}
	report := uuid.NewString()
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("premature"), State: contract.Completed, ReportRef: report}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("revision erased the replacement obligation", err)
	}
	newDelegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("replacement-child"), PlanVersion: 2, StepID: replacement.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("replacement-complete"), DelegationID: newDelegation.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("no-report"), State: contract.Completed}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("revision waived report publication", err)
	}
	source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	report = published.ID
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("final"), State: contract.Completed, ReportRef: report}); err != nil {
		t.Fatal(err)
	}
}

func TestGoalRevisionRejectsActiveAndInvalidWaivers(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	req := ReviseGoalRequest{Command: f.cmd("active-revision"), Goal: "Reduced goal", Reason: "Explicit user choice", SupersededRequiredStepIDs: []string{f.steps[0].ID}}
	if _, err := f.service.ReviseGoal(context.Background(), req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("fail"), DelegationID: d.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{uuid.NewString()}, {f.steps[0].ID, f.steps[0].ID}} {
		req.Command = f.cmd("invalid-" + uuid.NewString())
		req.SupersededRequiredStepIDs = ids
		if _, err := f.service.ReviseGoal(context.Background(), req); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal(err)
		}
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.GoalRevisions) != 0 || !reflect.DeepEqual(view.Document.Task.Usage, contract.Usage{ChildLaunches: 1}) {
		t.Fatal(view.Document)
	}
}

func TestPreStartGoalRevisionRequiresNewPlanEvenAfterQuestion(t *testing.T) {
	f, _ := selectedPlannerFixture(t)
	plan := strictPlannerPlan(f)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("revise"), Goal: "Inspect with the revised objective", Reason: "Explicit user change"}); err != nil {
		t.Fatal(err)
	}
	question, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd("ask"), Text: "Are these still the selected inputs?"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("answer"), QuestionID: question.EntityID, Text: "Yes"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("pending-answer-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("Start accepted an answer before a Planner decision processed it", err)
	}
	claim := uuid.NewString()
	turn, err := f.service.beginPlannerTurn(context.Background(), plannerTurnRequest{Command: f.cmd("answer-turn"), ClaimID: claim, PlanningOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := f.service.openPlannerDecision(context.Background(), plannerDecisionRequest{Command: f.cmd("answer-decision"), TurnID: turn.EntityID, ClaimID: claim, Index: 1})
	if err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	boundary := view.Document.PlannerTurns[turn.EntityID].Decisions[0]
	if len(boundary.MessageIDs) != 1 || boundary.MessageIDs[0] != answer.EntityID || boundary.Acknowledged {
		t.Fatal("fixture did not deliver the answer to its exact Planner decision", boundary)
	}
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	control := context.WithValue(context.Background(), controlLeaseKey{}, lease)
	if _, err := f.service.acknowledgePlannerMessages(control, plannerAckRequest{Command: f.cmd("answer-ack"), TurnID: turn.EntityID, ClaimID: claim, DecisionID: decision.EntityID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.completePlannerTurn(control, plannerFinishRequest{Command: f.cmd("answer-finished"), TurnID: turn.EntityID, ClaimID: claim, Status: "completed", Reply: "The user's clarification was processed before Start."}); err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if workspaceUnappliedMessages(&view.Document) || !view.Document.PlannerTurns[turn.EntityID].Decisions[0].Acknowledged {
		t.Fatal("the answer remained unprocessed after the proven decision", view.Document.Messages)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("stale-goal-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("old plan accepted a revised goal", err)
	}
	plan.Version = 2
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("new-plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 2, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
}

func TestGoalRevisionCannotDropUnknownOwnedWork(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	action, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("action"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("unknown"), EntityID: action.EntityID, Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("fail"), DelegationID: d.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("revise"), Goal: "Reduced goal", Reason: "User choice", SupersededRequiredStepIDs: []string{f.steps[0].ID}}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
}
