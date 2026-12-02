package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestSavedAnalysisNativePlanSchemaPreservesRolesAndRestrictsNewIDs(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	view.Document.Task.PlanningMode = contract.PlanningModeSavedAnalysis
	retained := map[string]string{}
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		id := uuid.NewString()
		retained[role] = id
		view.Document.Steps[id] = contract.Step{ID: id, Role: role, Status: "completed"}
	}
	binding := bindPlannerTools(view)
	raw := []byte(binding.planSchema())
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		sources := []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}}
		if role == "triage" {
			sources = []any{map[string]any{"kind": "step_result", "step_id": retained["recon"]}}
		}
		for _, candidate := range []struct {
			id      string
			allowed bool
		}{{retained[role], true}, {binding.newStepIDs[0], role == "recon"}, {uuid.NewString(), false}} {
			args := plannerBoundPlanArguments(view.Document.Task.ConstraintsRef, role, sources)
			args["steps"].([]map[string]any)[0]["id"] = candidate.id
			if plannerBoundAccepts(t, raw, args) != candidate.allowed {
				t.Fatalf("role %s identity %s: wrong admission", role, candidate.id)
			}
		}
		for otherRole, id := range retained {
			if otherRole == role {
				continue
			}
			args := plannerBoundPlanArguments(view.Document.Task.ConstraintsRef, role, sources)
			args["steps"].([]map[string]any)[0]["id"] = id
			if plannerBoundAccepts(t, raw, args) {
				t.Fatalf("%s reused retained %s identity", role, otherRole)
			}
		}
	}
	// Own admitted Recon steps can consume the stable pool without a new catalog.
	id := binding.newStepIDs[0]
	view.Document.Steps[id] = contract.Step{ID: id, Role: "recon"}
	if !binding.matches(view) {
		t.Fatal("own permitted replan invalidated binding")
	}
	view.Document.Steps[id] = contract.Step{ID: id, Role: "fuzzer"}
	if binding.matches(view) {
		t.Fatal("unadvertised role reused binding")
	}
	delete(view.Document.Steps, id)
	view.Document.Task.PlanningMode = ""
	if binding.matches(view) {
		t.Fatal("changed trusted intent reused old binding")
	}
}

func TestSavedAnalysisNativeCatalogContainsOnlyReconForNewTask(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	view.Document.Task.PlanningMode = contract.PlanningModeSavedAnalysis
	raw := plannerBoundSchemas(t, view)["propose_plan"]
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	var steps struct {
		Items struct {
			OneOf []json.RawMessage `json:"oneOf"`
		} `json:"items"`
	}
	if err := json.Unmarshal(schema.Properties["steps"], &steps); err != nil || len(steps.Items.OneOf) != 1 {
		t.Fatal("new task advertises extra role branches", err, string(raw))
	}
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, role, []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}})
		if plannerBoundAccepts(t, raw, args) != (role == "recon") {
			t.Fatal("new role not bound to trusted intent", role)
		}
	}
}

func TestSavedAnalysisNativeWrongRoleRejectedBeforeAckAndAuthorization(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	view.Document.Task.PlanningMode = contract.PlanningModeSavedAnalysis
	calls, acks, auth := 0, 0, 0
	_, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{
		Mode: plannersdk.ModePlanning, ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 1024, MaxSteps: 2, Input: `{}`,
		Tools:     (&Planner{}).phaseToolsPrepared(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view, nil),
		Authorize: func(context.Context, string) error { auth++; return nil },
		Boundary: func(context.Context) (string, func() error, error) {
			return `{}`, func() error { acks++; return nil }, nil
		},
		Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return plannerResponse(t, "propose_plan", plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, "fuzzer", []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}})), nil
		}),
	})
	if !errors.Is(err, contract.ErrInvalid) || calls != 1 || acks != 0 || auth != 0 {
		t.Fatal("wrong role crossed native admission", err, calls, acks, auth)
	}
}

func TestPlannerPlanningModeProjectionAndLegacySchema(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	binding := bindPlannerTools(view)
	legacy := strings.Replace(plannerBoundPlanSchema(view.Document.Task.InputRefs, view.Document.Task.ConstraintsRef), ","+plannerReporterStepSchema, "", 1)
	// Ordinary analysis branches retain their legacy language; Workspace owns new Reporter steps.
	expected := strings.ReplaceAll(legacy, plannerStepIDField, `"id":`+plannerIssuedIDSchema(binding.stepIDs)+`,"objective":`)
	if len(legacy) == 0 || binding.planSchema() != expected {
		t.Fatal("default schema changed with optional mode")
	}
	for _, mode := range []contract.PlanningMode{"", contract.PlanningModeSavedAnalysis} {
		view.Document.Task.PlanningMode = mode
		initial, err := plannerInitialContext(view)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := plannerBoundaryContext(view, 1, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{initial, fresh} {
			var projection struct {
				Mode  contract.PlanningMode `json:"planning_mode"`
				Roles []string              `json:"allowed_new_roles"`
			}
			if err := json.Unmarshal([]byte(raw), &projection); err != nil || string(projection.Mode) != plannerModeName(mode) || !reflect.DeepEqual(projection.Roles, plannerAllowedNewRoles(mode)) {
				t.Fatal("host intent missing from model context", raw, err)
			}
		}
	}
}

func TestPlanningModeSelectionFencePreservesLegacyAndBindsIntent(t *testing.T) {
	task := plannerStepPoolView(uuid.NewString()).Document.Task
	raw, _ := json.Marshal(struct {
		Selected, Approved string
		Inputs             []string
		Limits             contract.Limits
		State              contract.State
	}{task.ConstraintsRef, task.ApprovedConstraintsRef, task.InputRefs, task.Limits, task.State})
	sum := sha256.Sum256(raw)
	legacy := hex.EncodeToString(sum[:])
	if plannerSelectionHash(task) != legacy {
		t.Fatal("empty intent changed existing decision/ACK fence")
	}
	task.PlanningMode = contract.PlanningModeSavedAnalysis
	if plannerSelectionHash(task) == legacy {
		t.Fatal("saved intent absent from decision/ACK fence")
	}
}

func TestPlannerNativeReporterRequiresAnAcceptedIdentity(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	source := []any{map[string]any{"kind": "snapshot", "id": uuid.NewString()}}
	args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, "reporter", source)
	if plannerBoundAccepts(t, plannerBoundSchemas(t, view)["propose_plan"], args) {
		t.Fatal("ordinary planning advertised an unprepared Reporter")
	}
	id := uuid.NewString()
	view.Document.Steps[id] = contract.Step{ID: id, Role: "reporter"}
	args["steps"].([]map[string]any)[0]["id"] = id
	raw := plannerBoundSchemas(t, view)["propose_plan"]
	if !plannerBoundAccepts(t, raw, args) {
		t.Fatal("accepted Reporter identity was hidden")
	}
	args["steps"].([]map[string]any)[0]["id"] = bindPlannerSteps(view).NewIDs[0]
	if plannerBoundAccepts(t, raw, args) {
		t.Fatal("retained Reporter branch admitted a new identity")
	}
}
