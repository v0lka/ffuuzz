package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

func selectedPlannerFixture(t *testing.T) (fixture, string) {
	t.Helper()
	f := foundation(t, false, 2)
	for slot := range f.steps {
		f.steps[slot].ID = plannerStepID(f.id, slot)
	}
	id := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: id, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":"fixture"}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	refs := []string{id}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("select"), InputRefs: refs, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	refs[0] = uuid.NewString()
	view, _ := f.service.Get(context.Background(), f.id)
	if !reflect.DeepEqual(view.Document.Task.InputRefs, []string{id}) {
		t.Fatal("selection retained caller-owned slice")
	}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}}})
	f.steps[1].Role = "fuzzer"
	f.steps[1].DependsOn = []string{f.steps[0].ID}
	f.steps[1].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: f.steps[0].ID}}})
	return f, id
}

func strictPlannerPlan(f fixture) contract.Plan {
	return contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}
}

func completeReconDependency(t *testing.T, f fixture) string {
	t.Helper()
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("recon-delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	result := readyResult()
	result.Data = factoryJSON(t, roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}})
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("recon-complete"), DelegationID: d.EntityID, Status: "completed", Result: result}); err != nil {
		t.Fatal(err)
	}
	return d.EntityID
}

func TestPlannerFutureResultsResolveOnlyAfterCommittedDependency(t *testing.T) {
	f, snapshotID := selectedPlannerFixture(t)
	before := append([]byte{}, f.steps[1].Input...)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("strict-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	recon, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[0].ID)
	if err != nil || !reflect.DeepEqual(recon.Sources, []roles.Source{{Kind: "snapshot", ID: snapshotID}}) {
		t.Fatal(recon, err)
	}
	if _, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[1].ID); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("future result resolved before completion", err)
	}
	resultID := completeReconDependency(t, f)
	resolved, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[1].ID)
	if err != nil || resolved.CompletionCondition != "run_terminal" || !reflect.DeepEqual(resolved.Sources, []roles.Source{{Kind: "step_result", ID: resultID}}) {
		t.Fatal(resolved, err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if string(view.Document.Plans[0].Steps[1].Input) != string(before) || view.Document.Plans[0].InputVersion != 1 {
		t.Fatal("resolver rewrote the immutable plan")
	}
}

func TestPlannerRejectsUnselectedAndMalformedBindings(t *testing.T) {
	tests := []struct {
		name  string
		input func(f fixture, snapshotID string) json.RawMessage
		want  error
	}{
		{"unknown-field", func(_ fixture, id string) json.RawMessage {
			return json.RawMessage(`{"input_sources":[{"kind":"snapshot","id":"` + id + `"}],"shell":"pwd"}`)
		}, contract.ErrInvalid},
		{"duplicate-field", func(_ fixture, id string) json.RawMessage {
			return json.RawMessage(`{"input_sources":[{"kind":"snapshot","id":"` + id + `","id":"` + id + `"}]}`)
		}, contract.ErrInvalid},
		{"case-variant-field", func(_ fixture, id string) json.RawMessage {
			return json.RawMessage(`{"input_sources":[{"kind":"snapshot","id":"` + id + `"}],"COMPLETION_CONDITION":"run_terminal"}`)
		}, contract.ErrInvalid},
		{"null-source", func(fixture, string) json.RawMessage { return json.RawMessage(`{"input_sources":[null]}`) }, contract.ErrInvalid},
		{"wrong-kind-field", func(_ fixture, id string) json.RawMessage {
			return factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", ID: id}}})
		}, contract.ErrInvalid},
		{"missing-dependency", func(f fixture, id string) json.RawMessage {
			return factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}, {Kind: "step_result", StepID: f.steps[1].ID}}})
		}, contract.ErrPermission},
		{"duplicate-source", func(_ fixture, id string) json.RawMessage {
			return factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}, {Kind: "snapshot", ID: id}}})
		}, contract.ErrInvalid},
		{"unselected-constraints", func(f fixture, _ string) json.RawMessage {
			return factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: f.constraints}}})
		}, contract.ErrPermission},
		{"completion-on-recon", func(_ fixture, id string) json.RawMessage {
			return factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}}, CompletionCondition: "run_terminal"})
		}, contract.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, id := selectedPlannerFixture(t)
			f.steps[0].Input = tt.input(f, id)
			_, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("invalid-plan"), Plan: strictPlannerPlan(f)})
			if !errors.Is(err, tt.want) {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if view.Document.Task.PlanVersion != 0 {
				t.Fatal("invalid plan was partially accepted")
			}
		})
	}
}

func TestPlannerStartRechecksSelectedSnapshotAvailability(t *testing.T) {
	f, id := selectedPlannerFixture(t)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	f.store.mu.Lock()
	snapshot := f.store.snapshots[f.id+id]
	snapshot.ExpiresAt = time.Now().Add(-time.Second)
	f.store.snapshots[f.id+id] = snapshot
	f.store.mu.Unlock()
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if !view.Document.Task.StartedAt.IsZero() {
		t.Fatal("unavailable input started task deadline")
	}
}

func TestPlannerCannotSubstituteAnotherOwnedInputSnapshot(t *testing.T) {
	f, _ := selectedPlannerFixture(t)
	id := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: id, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":"not granted"}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}}})
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("substitute-input"), Plan: strictPlannerPlan(f)}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal(err)
	}
}

func TestPlannerReporterAcceptsExactOwnedReportSnapshot(t *testing.T) {
	f, _ := selectedPlannerFixture(t)
	id := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: id, TaskID: f.id, Kind: "report", Content: []byte(`{"facts":[]}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.steps = f.steps[:1]
	f.steps[0].Role = "reporter"
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: id}}})
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("reporter-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	resolved, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[0].ID)
	if err != nil || !reflect.DeepEqual(resolved.Sources, []roles.Source{{Kind: "snapshot", ID: id}}) {
		t.Fatal(resolved, err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.ReportRef != "" {
		t.Fatal("binding prematurely published the task report")
	}
}

func TestPlannerCannotCloneAcceptedWorkUnderFreshStepIdentity(t *testing.T) {
	f, _ := selectedPlannerFixture(t)
	f.steps = f.steps[:1]
	plan := strictPlannerPlan(f)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	completeReconDependency(t, f)
	clone := f.steps[0]
	clone.ID = uuid.NewString()
	plan.Version = 2
	plan.Steps = []contract.Step{clone}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("clone-completed"), Plan: plan}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("accepted work received another dispatcher identity", err)
	}
	clone.Objective = "Inspect the selected sources for a different purpose"
	plan.Steps = []contract.Step{clone}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("different-objective"), Plan: plan}); err != nil {
		t.Fatal("the same role could not perform different work", err)
	}
}

func TestPlannerSelectionFrozenAfterStartAndAuthorityCannotBeProposed(t *testing.T) {
	f, id := selectedPlannerFixture(t)
	other := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: other, TaskID: f.id, Kind: "constraints", Content: []byte(fixturePolicy), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	plan := strictPlannerPlan(f)
	plan.ConstraintsRef = other
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("forged-authority"), Plan: plan}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal(err)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("late-selection"), InputRefs: []string{id}, ConstraintsRef: other}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("approve"), ConstraintsRef: other, Limits: view.Document.Task.Limits}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[0].ID); err != nil {
		t.Fatal("later user approval made immutable input binding unavailable", err)
	}
}

func TestQuestionAnswerRestoresPreStartState(t *testing.T) {
	for _, ready := range []bool{false, true} {
		name := "planning"
		if ready {
			name = "ready"
		}
		t.Run(name, func(t *testing.T) {
			f := foundation(t, false, 1)
			want := contract.Planning
			if ready {
				want = contract.Ready
				if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: strictPlannerPlan(f)}); err != nil {
					t.Fatal(err)
				}
			}
			question, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd("ask"), Text: "Which selected inputs should be used?"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("answer"), QuestionID: question.EntityID, Text: "Use the selected snapshot"}); err != nil {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if view.Document.Task.State != want || !view.Document.Task.StartedAt.IsZero() || !view.Document.Task.DeadlineAt.IsZero() {
				t.Fatal(view.Document.Task)
			}
		})
	}
}
