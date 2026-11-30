package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func planningIntentFixture(t *testing.T) fixture {
	t.Helper()
	store := newMemoryStore()
	service, err := New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	r, err := service.Create(context.Background(), CreateRequest{Key: "create", Goal: "Analyze saved traffic metadata", BackendID: "local", PlanningMode: contract.PlanningModeSavedAnalysis})
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{service: service, store: store, id: r.TaskID, constraints: uuid.NewString()}
	inputID := uuid.NewString()
	for _, snapshot := range []contract.Snapshot{
		{ID: f.constraints, TaskID: f.id, Kind: "constraints", Content: []byte(fixturePolicy), ExpiresAt: time.Now().Add(time.Hour)},
		{ID: inputID, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":"saved metadata"}`), ExpiresAt: time.Now().Add(time.Hour)},
	} {
		if err := service.PutSnapshot(context.Background(), snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("select"), InputRefs: []string{inputID}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	f.steps = []contract.Step{{ID: plannerStepID(f.id, 0), Role: "recon", Objective: "Inspect selected saved metadata", Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: inputID}}}), DependsOn: []string{}, Required: true}}
	return f
}

func TestPlanningModeCreateValidationIdentityAndPublicProjection(t *testing.T) {
	f := foundation(t, false, 0)
	w := &Workspace{service: f.service}
	for _, mode := range []contract.PlanningMode{"saved-analysis", "SAVED_ANALYSIS", " saved_analysis", "unrestricted"} {
		before := len(f.store.docs)
		if _, err := w.Create(context.Background(), uuid.NewString(), contract.AutopilotCreateRequest{Goal: "Saved data", BackendID: "local", PlanningMode: mode}); !errors.Is(err, contract.ErrInvalid) || len(f.store.docs) != before {
			t.Fatalf("invalid mode %q created a task: %v", mode, err)
		}
	}
	req := contract.AutopilotCreateRequest{Goal: "Saved data", BackendID: "local", PlanningMode: contract.PlanningModeSavedAnalysis}
	key := uuid.NewString()
	first, err := w.Create(context.Background(), key, req)
	if err != nil || first.Receipt == nil {
		t.Fatal(first, err)
	}
	retried, err := w.Create(context.Background(), key, req)
	if err != nil || retried.Receipt == nil || *first.Receipt != *retried.Receipt {
		t.Fatal("same intent did not recover its original receipt", retried, err)
	}
	view, err := f.service.Get(context.Background(), first.Receipt.TaskID)
	if err != nil || view.Document.Task.PlanningMode != contract.PlanningModeSavedAnalysis || workspaceTask(view.Document.Task).PlanningMode != contract.PlanningModeSavedAnalysis {
		t.Fatal("trusted creation intent was not stored/projected", view, err)
	}
	req.PlanningMode = ""
	if _, err := w.Create(context.Background(), key, req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("same create key widened intent", err)
	}
	legacy, err := f.service.Create(context.Background(), CreateRequest{Key: "legacy-fingerprint", Goal: "Saved data", BackendID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	want := identity("", "legacy-fingerprint", "create", struct {
		Goal, BackendID string
		Limits          contract.Limits
	}{"Saved data", "local", contract.DefaultLimits()})
	if legacy.Fingerprint != want.Fingerprint {
		t.Fatal("omitted mode changed the historical create fingerprint")
	}
}

func TestSavedAnalysisPlanRejectsNewEffectRolesBeforeAnyCommit(t *testing.T) {
	for _, path := range []string{"propose", "put"} {
		for _, role := range []string{"fuzzer", "triage", "reporter"} {
			t.Run(path+"/"+role, func(t *testing.T) {
				f := planningIntentFixture(t)
				before, _ := f.service.Get(context.Background(), f.id)
				plan := strictPlannerPlan(f)
				step := f.steps[0]
				step.ID, step.Role = plannerStepID(f.id, 1), role
				plan.Steps = append(plan.Steps, step)
				req := PutPlanRequest{Command: f.cmd("forbidden-role"), Plan: plan}
				call := f.service.ProposePlan
				if path == "put" {
					call = f.service.PutPlan
				}
				if _, err := call(context.Background(), req); !errors.Is(err, contract.ErrPermission) {
					t.Fatal("new role outside creation intent was accepted", err)
				}
				after, _ := f.service.Get(context.Background(), f.id)
				if !reflect.DeepEqual(before, after) {
					t.Fatal("rejected intent spent a version, receipt, replan or task state")
				}
			})
		}
	}
}

func TestSavedAnalysisIntentSurvivesGoalRevisionAndSharedReplanBudget(t *testing.T) {
	f := planningIntentFixture(t)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("initial-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("revise"), Goal: "Fuzz the target now", Reason: "Goal text does not widen creation intent"}); err != nil {
		t.Fatal(err)
	}
	plan := strictPlannerPlan(f)
	plan.Version = 2
	newStep := f.steps[0]
	newStep.ID, newStep.Role = plannerStepID(f.id, 1), "fuzzer"
	plan.Steps = append(plan.Steps, newStep)
	before, _ := f.service.Get(context.Background(), f.id)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("new-fuzzer"), Plan: plan}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("goal text widened intent", err)
	}
	after, _ := f.service.Get(context.Background(), f.id)
	if !reflect.DeepEqual(before, after) || after.Document.Task.PlanningMode != contract.PlanningModeSavedAnalysis {
		t.Fatal("rejected role changed saved intent or cumulative state")
	}
	plan.Steps[1].Role, plan.Steps[1].Objective = "recon", "Inspect another aspect of the same saved metadata"
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("new-recon"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	after, _ = f.service.Get(context.Background(), f.id)
	if after.Document.Task.Usage.Replans != 1 || after.Document.Task.StartedAt != before.Document.Task.StartedAt || after.Document.Task.DeadlineAt != before.Document.Task.DeadlineAt || len(after.Document.Plans) != 2 {
		t.Fatal("saved analysis reset shared execution budget or history")
	}
}

func TestPlanningIntentRetainsHistoricalRolesAndImmutableRequiredGraph(t *testing.T) {
	doc := contract.Document{Task: contract.Task{PlanningMode: contract.PlanningModeSavedAnalysis}, Steps: map[string]contract.Step{}}
	plan := contract.Plan{ConstraintsRef: uuid.NewString()}
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		step := contract.Step{ID: uuid.NewString(), Role: role, Objective: "Retained obligation", Input: json.RawMessage(`{}`), DependsOn: []string{}, Required: true, Status: "pending"}
		doc.Steps[step.ID] = step
		plan.Steps = append(plan.Steps, step)
	}
	if err := admitPlanningIntent(&doc, plan, ""); err != nil {
		t.Fatal("existing roles were removed from accepted history", err)
	}
	if err := validatePlan(plan, &doc); err != nil {
		t.Fatal(err)
	}
	plan.Steps = plan.Steps[:3]
	if err := validatePlan(plan, &doc); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("intent erased a required historical role", err)
	}
	plan.Steps[1].Role = "recon"
	if err := validatePlan(plan, &doc); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("intent rewrote an accepted identity", err)
	}
}

func TestSavedAnalysisHostReporterRequiresExactCurrentSourceAndPlan(t *testing.T) {
	for _, change := range []string{"none", "model-path", "source-missing", "source-foreign", "stale-facts", "changed-retained", "extra-recon", "changed-reporter", "required-reporter"} {
		t.Run(change, func(t *testing.T) {
			f := planningIntentFixture(t)
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("initial-plan"), Plan: strictPlannerPlan(f)}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			completeReconDependency(t, f)
			snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
			if err != nil || source.PlanningMode != contract.PlanningModeSavedAnalysis {
				t.Fatal("report source omitted trusted intent", source, err)
			}
			plan := contract.Plan{Version: 2, ConstraintsRef: f.constraints, Steps: append(append([]contract.Step{}, f.steps...), workspaceReporterStep(snapshot.ID))}
			sourceID := snapshot.ID
			switch change {
			case "source-missing":
				sourceID = uuid.NewString()
				plan.Steps[1] = workspaceReporterStep(sourceID)
			case "source-foreign":
				foreign := foundation(t, false, 0)
				sourceID = reportServiceCapture(t, foreign, reportServiceEmptyPorts(t)).ID
				plan.Steps[1] = workspaceReporterStep(sourceID)
			case "stale-facts":
				if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("new-guidance"), Text: "New facts after capture"}); err != nil {
					t.Fatal(err)
				}
			case "changed-retained":
				plan.Steps[0].Objective = "Different accepted work"
			case "extra-recon":
				step := f.steps[0]
				step.ID, step.Objective = plannerStepID(f.id, 2), "Extra unprepared analysis"
				plan.Steps = append(plan.Steps, step)
			case "changed-reporter":
				plan.Steps[1].ID = plannerStepID(f.id, 1)
			case "required-reporter":
				plan.Steps[1].Required = true
			}
			before, _ := f.service.Get(context.Background(), f.id)
			req := PutPlanRequest{Command: f.cmd("report-plan"), Plan: plan}
			var receipt contract.Receipt
			if change == "model-path" {
				receipt, err = f.service.ProposePlan(context.Background(), req)
			} else {
				receipt, err = f.service.proposeReporterPlan(context.Background(), req, sourceID)
			}
			after, _ := f.service.Get(context.Background(), f.id)
			if change == "none" {
				if err != nil || receipt.TaskID != f.id || after.Document.Task.PlanVersion != 2 || after.Document.Task.Usage.Replans != 1 || len(after.Document.Steps) != 2 {
					t.Fatal("exact host Reporter did not retain ordinary plan admission", receipt, after, err)
				}
			} else if err == nil || !reflect.DeepEqual(before, after) {
				t.Fatal("host Reporter exception widened authority or spent rejected state", change, after, err)
			}
		})
	}
}
