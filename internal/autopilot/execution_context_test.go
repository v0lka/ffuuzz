package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func executionContextView(count int) *contract.View {
	view := &contract.View{Document: contract.Document{
		Task:  contract.Task{ID: uuid.NewString(), State: contract.Running, Epoch: "PRIVATE_EXECUTION_EPOCH", Goal: "Inspect selected saved inputs", PlanVersion: 1, StartedAt: time.Now().UTC(), DeadlineAt: time.Now().Add(time.Hour), Limits: contract.DefaultLimits()},
		Steps: map[string]contract.Step{}, Delegations: map[string]contract.Delegation{}, Actions: map[string]contract.Action{}, Resources: map[string]contract.Resource{},
	}}
	plan := contract.Plan{Version: 1, ConstraintsRef: uuid.NewString(), InputVersion: 1, Steps: []contract.Step{}}
	for i := range count {
		step := contract.Step{ID: uuid.NewString(), Role: "recon", Objective: fmt.Sprintf("Inspect saved input %d", i), Input: json.RawMessage(`{"PRIVATE_EXECUTION_INPUT":true}`), DependsOn: []string{}, Required: true, Status: "pending"}
		plan.Steps = append(plan.Steps, step)
		view.Document.Steps[step.ID] = step
	}
	view.Document.Plans = []contract.Plan{plan}
	return view
}

func executionContextJSON(t *testing.T, view *contract.View) *plannerExecutionContext {
	t.Helper()
	raw, err := plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, []contract.Message{})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Execution *plannerExecutionContext `json:"execution_context"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.Execution
}

func TestExecutionContextFindsCandidatesBeyondCompletedPrefixAndBoundsItsPage(t *testing.T) {
	view := executionContextView(12)
	for _, planned := range view.Document.Plans[0].Steps[:9] {
		step := view.Document.Steps[planned.ID]
		step.Status = "completed"
		view.Document.Steps[step.ID] = step
	}
	brief := executionContextJSON(t, view)
	want := []plannerExecutionCandidate{}
	for _, step := range view.Document.Plans[0].Steps[9:] {
		want = append(want, plannerExecutionCandidate{ID: step.ID, Role: step.Role})
	}
	if brief == nil || brief.PlanStepCount != 12 || brief.CandidateCount != 3 || brief.Truncated || !reflect.DeepEqual(brief.CandidateSteps, want) || brief.CurrentPlanVersion != 1 || brief.NextPlanVersion != 2 || !brief.ReplanBudgetAvailable {
		t.Fatal("initial zero-detail context omitted later executable accepted IDs", brief)
	}
	all := executionContextView(12)
	brief = executionContextJSON(t, all)
	if brief.CandidateCount != 12 || len(brief.CandidateSteps) != 8 || !brief.Truncated || brief.PlanStepCount != 12 {
		t.Fatal("candidate inventory lost its exact count or exceeded its bounded page", brief)
	}
	for i, candidate := range brief.CandidateSteps {
		if candidate.ID != all.Document.Plans[0].Steps[i].ID {
			t.Fatal("candidate ordering did not preserve accepted plan order", brief.CandidateSteps)
		}
	}
}

func TestExecutionContextPreservesDependenciesOwnershipAndCurrentPlanMembership(t *testing.T) {
	view := executionContextView(6)
	steps := view.Document.Plans[0].Steps
	dependency := view.Document.Steps[steps[1].ID]
	dependency.DependsOn = []string{steps[0].ID}
	view.Document.Steps[dependency.ID] = dependency
	view.Document.Plans[0].Steps[1] = dependency
	accepted := uuid.NewString()
	view.Document.Delegations[accepted] = contract.Delegation{ID: accepted, StepID: steps[2].ID, Status: "completed", Execution: &contract.DelegationExecution{ClaimID: "PRIVATE_EXECUTION_CLAIM", Input: []byte("PRIVATE_EXECUTION_BYTES")}}
	view.Document.GoalRevisions = []contract.GoalRevision{{Version: 2, SupersededRequiredStepIDs: []string{steps[3].ID}}}
	failed := view.Document.Steps[steps[4].ID]
	failed.Status = "failed"
	view.Document.Steps[failed.ID] = failed
	historical := contract.Step{ID: uuid.NewString(), Role: "triage", Status: "pending"}
	view.Document.Steps[historical.ID] = historical // Outside the current accepted plan.
	brief := executionContextJSON(t, view)
	want := []plannerExecutionCandidate{{ID: steps[0].ID, Role: "recon"}, {ID: steps[5].ID, Role: "recon"}}
	if brief.PlanStepCount != 6 || brief.CandidateCount != 2 || !reflect.DeepEqual(brief.CandidateSteps, want) || brief.OwnedWorkPending {
		t.Fatal("dependency readiness advertised accepted, superseded, failed or historical work", brief)
	}
	first := view.Document.Steps[steps[0].ID]
	first.Status = "completed"
	view.Document.Steps[first.ID] = first
	brief = executionContextJSON(t, view)
	if brief.CandidateCount != 2 || len(brief.CandidateSteps) != 2 || brief.CandidateSteps[0].ID != dependency.ID {
		t.Fatal("a completed prerequisite did not refresh the candidate IDs", brief)
	}
	for _, status := range []string{"running", "unknown"} {
		resourceID := uuid.NewString()
		view.Document.Resources[resourceID] = contract.Resource{ID: resourceID, Kind: "run", ResourceID: uuid.NewString(), Status: status}
		brief = executionContextJSON(t, view)
		if !brief.OwnedWorkPending || brief.CandidateCount != 0 || len(brief.CandidateSteps) != 0 {
			t.Fatal("owned external work was presented as fresh delegation capacity", brief)
		}
		delete(view.Document.Resources, resourceID)
	}
}

func TestExecutionContextRequiresStartAndRetainsFiniteReplanBudgetHints(t *testing.T) {
	view := executionContextView(1)
	view.Document.Task.StartedAt = time.Time{}
	view.Document.Task.State = contract.Ready
	if brief := executionContextJSON(t, view); brief != nil {
		t.Fatal("pre-Start context advertised an execution handoff", brief)
	}
	view.Document.Task.StartedAt, view.Document.Task.State = time.Now().UTC(), contract.Running
	view.Document.Task.Usage.Replans = view.Document.Task.Limits.Replans
	brief := executionContextJSON(t, view)
	if brief.ReplanBudgetAvailable || brief.NextPlanVersion != 0 || brief.CandidateCount != 1 {
		t.Fatal("exhausted replanning budget hid existing executable work or advertised another version", brief)
	}
	view.Document.Task.Usage.Replans = 0
	view.Document.Task.PlanVersion = contract.MaxPlans
	view.Document.Plans[0].Version = contract.MaxPlans
	brief = executionContextJSON(t, view)
	if brief.CurrentPlanVersion != contract.MaxPlans || brief.ReplanBudgetAvailable || brief.NextPlanVersion != 0 || brief.CandidateCount != 1 {
		t.Fatal("accepted plan history advertised an out-of-contract fifth version", brief)
	}
	view.StopRequested = true
	brief = executionContextJSON(t, view)
	if brief.CandidateCount != 0 || len(brief.CandidateSteps) != 0 {
		t.Fatal("independent Stop left a candidate for new dispatch", brief)
	}
}

func TestExecutionContextSerializationPreservesEscapedGoalMessagesAndPrivateBoundaries(t *testing.T) {
	view := executionContextView(12)
	view.Document.Task.Goal = strings.Repeat("\x01", 4096)
	raw, err := plannerInitialContext(view)
	if err != nil || len(raw) > 32<<10 || strings.Contains(raw, "PRIVATE_EXECUTION") {
		t.Fatal("bounded execution refs exposed private state or overflowed an escaped goal", len(raw), err)
	}
	var initial struct {
		Goal string `json:"goal"`
	}
	if json.Unmarshal([]byte(raw), &initial) != nil || initial.Goal != view.Document.Task.Goal {
		t.Fatal("initial serialization trimmed the actual goal")
	}
	if execution := executionContextJSON(t, view); execution == nil || execution.CandidateCount != 12 {
		t.Fatal("fresh boundary lost handoff identity")
	}
	brief := projectPlannerExecution(view)
	messages := []contract.Message{{ID: uuid.NewString(), Kind: "user", Text: strings.Repeat("a", 4096)}, {ID: uuid.NewString(), Kind: "answer", QuestionID: uuid.NewString(), Text: ""}}
	value := map[string]any{"goal": view.Document.Task.Goal, "user_messages": messages, "execution_context": brief}
	empty := *brief
	empty.CandidateSteps = []plannerExecutionCandidate{}
	minimum := map[string]any{"goal": view.Document.Task.Goal, "user_messages": messages, "execution_context": &empty}
	base, _ := json.Marshal(minimum)
	// Place valid user text close to the limit. The optional candidate page
	// must shrink; the exact two message IDs and both texts must survive.
	padding := (32 << 10) - len(base) - 32
	if padding < 1 || padding > 4096 {
		t.Fatal("invalid bounded-text fixture padding", padding)
	}
	messages[1].Text = strings.Repeat("b", padding)
	rendered, err := plannerExecutionOutput(value, brief)
	var output struct {
		Goal      string                   `json:"goal"`
		Messages  []contract.Message       `json:"user_messages"`
		Execution *plannerExecutionContext `json:"execution_context"`
	}
	if err != nil || len(rendered) > 32<<10 || json.Unmarshal([]byte(rendered), &output) != nil || output.Goal != view.Document.Task.Goal || !reflect.DeepEqual(output.Messages, messages) || output.Execution == nil || output.Execution.CandidateCount != 12 || !output.Execution.Truncated || len(output.Execution.CandidateSteps) >= 8 {
		t.Fatal("size fitting cut user content instead of optional candidates", len(rendered), err, output.Execution)
	}
	messages[1].Text += strings.Repeat("c", 256)
	if _, err := plannerExecutionOutput(value, brief); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("an oversized mandatory envelope was silently trimmed", err)
	}
}

func TestPlanVersionConflictIsDistinctFromExhaustedReplanCapacity(t *testing.T) {
	f, _ := selectedPlannerFixture(t)
	plan := strictPlannerPlan(f)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("accepted-plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("wrong-version"), Plan: plan}); !errors.Is(err, contract.ErrConflict) || errors.Is(err, contract.ErrLimit) {
		t.Fatal("an unchanged plan version was classified as spent budget", err)
	}
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Task.Limits.Replans = 0
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	plan.Version = 2
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("actual-replan-cap"), Plan: plan}); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("a valid next version bypassed its explicit replan cap", err)
	}
	plan.Version = 1
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("stale-version-at-cap"), Plan: plan}); !errors.Is(err, contract.ErrConflict) || errors.Is(err, contract.ErrLimit) {
		t.Fatal("stale identity at full capacity was presented as budget exhaustion", err)
	}
}
