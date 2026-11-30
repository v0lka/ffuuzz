package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func plannerStepPoolView(taskID string) *contract.View {
	return &contract.View{Document: contract.Document{Task: contract.Task{ID: taskID, State: contract.Planning, ConstraintsRef: uuid.NewString(), InputRefs: []string{uuid.NewString()}}, Steps: map[string]contract.Step{}}}
}

func TestPlannerIssuedStepIDsAreStableCanonicalTaskLocalCandidates(t *testing.T) {
	task, otherTask := uuid.NewString(), uuid.NewString()
	seen := map[string]bool{}
	for slot := range contract.MaxSteps {
		id := plannerStepID(task, slot)
		parsed, err := uuid.Parse(id)
		if err != nil || !validID(id) || parsed.Version() != 5 || id != plannerStepID(task, slot) || id == plannerStepID(otherTask, slot) || seen[id] {
			t.Fatal("host-issued identity is unstable, noncanonical or crosses task boundaries", slot, err)
		}
		seen[id] = true
	}
	for _, test := range []struct {
		task string
		slot int
	}{{task, -1}, {task, contract.MaxSteps}, {"not-a-task-id", 0}} {
		if plannerStepID(test.task, test.slot) != "" {
			t.Fatal("an invalid task/slot issued an identity")
		}
	}
	view := plannerStepPoolView(task)
	first := bindPlannerSteps(view)
	view.Document.Task.PlanVersion = 4
	view.Document.Plans = []contract.Plan{{Version: 1}, {Version: 2}, {Version: 3}, {Version: 4}}
	if next := bindPlannerSteps(view); !reflect.DeepEqual(first, next) || len(next.IDs) != contract.MaxSteps || len(next.NewIDs) != contract.MaxSteps {
		t.Fatal("plan versions minted additional pools or changed existing deterministic identities")
	}
	first.IDs[0], first.NewIDs[0] = "caller mutation", "caller mutation"
	if next := bindPlannerSteps(view); !validID(next.IDs[0]) || !validID(next.NewIDs[0]) {
		t.Fatal("issued identity lists retained a caller-owned slice")
	}
}

func TestPlannerIssuedStepCapacityIncludesRetainedHistoricalSteps(t *testing.T) {
	for _, count := range []int{0, 1, 7, 31, 32} {
		t.Run(fmt.Sprintf("retained_%d", count), func(t *testing.T) {
			view := plannerStepPoolView(uuid.NewString())
			existing := []string{}
			for i := range count {
				id := uuid.NewString()
				if i == 0 {
					id = plannerStepID(view.Document.Task.ID, 0)
				}
				view.Document.Steps[id] = contract.Step{ID: id, Status: "completed"}
				existing = append(existing, id)
			}
			slices.Sort(existing)
			// Historical rows remain counted even when the current plan is empty.
			view.Document.Task.PlanVersion = 4
			view.Document.Plans = []contract.Plan{{Version: 1}, {Version: 4, Steps: []contract.Step{}}}
			binding := bindPlannerSteps(view)
			if len(binding.IDs) != contract.MaxSteps || len(binding.NewIDs) != contract.MaxSteps-count || !slices.Equal(binding.IDs[:count], existing) {
				t.Fatal("identity capacity ignored cumulative history or lost retained IDs", count, binding)
			}
			seen := map[string]bool{}
			for _, id := range binding.IDs {
				if !validID(id) || seen[id] {
					t.Fatal("issued and historical domains overlap or contain invalid identities")
				}
				seen[id] = true
			}
			for _, id := range binding.NewIDs {
				if _, exists := view.Document.Steps[id]; exists || !slices.Contains(binding.IDs, id) {
					t.Fatal("an existing row was advertised as a new step")
				}
			}
			if len(view.Document.Steps) != count {
				t.Fatal("issuing candidate IDs reserved or persisted steps")
			}
		})
	}
}

func TestPlannerIssuedStepSchemasAdmitMixedGraphAndRejectUnissuedReferences(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	existing := uuid.NewString()
	view.Document.Steps[existing] = contract.Step{ID: existing, Status: "completed"}
	issued := bindPlannerSteps(view)
	fresh := issued.NewIDs[0]
	schema := plannerBoundSchemas(t, view)["propose_plan"]
	base := plannerBoundPlanArguments(view.Document.Task.ConstraintsRef, "recon", []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}})
	first := base["steps"].([]map[string]any)[0]
	first["id"] = existing
	base["steps"] = []map[string]any{first, {"id": fresh, "role": "triage", "objective": "Inspect a retained dependency result",
		"input": map[string]any{"input_sources": []any{map[string]any{"kind": "step_result", "step_id": existing}}}, "depends_on": []string{existing}, "required": true}}
	base["version"] = 2
	if !plannerBoundAccepts(t, schema, base) {
		t.Fatal("finite identity schema rejected an existing plus host-issued dependency graph")
	}
	for _, test := range []struct {
		name string
		path []any
		id   string
	}{
		{"new_step_label", []any{"steps", 1, "id"}, "recon-1"},
		{"unissued_canonical_step", []any{"steps", 1, "id"}, uuid.NewString()},
		{"foreign_task_pool", []any{"steps", 1, "id"}, plannerStepID(uuid.NewString(), 0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := copyJSON(base)
			plannerSetContractID(args, test.path, test.id)
			if plannerBoundAccepts(t, schema, args) {
				t.Fatal("an unissued graph identity passed the actual phase schema")
			}
		})
	}
	full := copyJSON(view)
	for _, id := range issued.NewIDs {
		full.Document.Steps[id] = contract.Step{ID: id, Status: "completed"}
	}
	if len(bindPlannerSteps(full).NewIDs) != 0 || plannerBoundAccepts(t, plannerBoundSchemas(t, full)["propose_plan"], plannerBoundPlanArguments(view.Document.Task.ConstraintsRef, "recon", []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}})) {
		t.Fatal("full historical capacity advertised or admitted a newly invented identity")
	}
}

func TestPlannerIssuedStepBindingAllowsOwnReplanAndFencesExternalIdentities(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	existing := uuid.NewString()
	view.Document.Steps[existing] = contract.Step{ID: existing}
	issued := bindPlannerSteps(view)
	binding := bindPlannerTools(view)
	if !binding.matches(view) {
		t.Fatal("a fresh issued binding rejected its own source view")
	}
	view.Document.Steps[issued.NewIDs[0]] = contract.Step{ID: issued.NewIDs[0]}
	view.Document.Task.PlanVersion = 2
	if !binding.matches(view) {
		t.Fatal("accepting a step from the fixed issued set invalidated its own interaction")
	}
	foreign := uuid.NewString()
	view.Document.Steps[foreign] = contract.Step{ID: foreign}
	if binding.matches(view) {
		t.Fatal("a trusted external step outside the initial advertised domain reused the old binding")
	}
	delete(view.Document.Steps, foreign)
	if !binding.matches(view) {
		t.Fatal("external identity check mutated the original binding")
	}
}

func TestPlannerNativeUnissuedStepIDsStopBeforeAcknowledgement(t *testing.T) {
	for _, kind := range []string{"label", "foreign_uuid"} {
		t.Run(kind, func(t *testing.T) {
			view := plannerStepPoolView(uuid.NewString())
			calls, acks, auth := 0, 0, 0
			_, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{Mode: plannersdk.ModePlanning, ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 1024, MaxSteps: 2, Input: `{}`,
				Tools:     (&Planner{}).phaseToolsPrepared(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view, nil),
				Authorize: func(context.Context, string) error { auth++; return nil },
				Boundary: func(context.Context) (string, func() error, error) {
					return `{}`, func() error { acks++; return nil }, nil
				},
				Caller: factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
					calls++
					args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, "recon", []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}})
					step := args["steps"].([]map[string]any)[0]
					switch kind {
					case "label":
						step["id"] = "recon-1"
					case "foreign_uuid":
						step["id"] = uuid.NewString()
					}
					return plannerResponse(t, "propose_plan", args), nil
				})})
			if !errors.Is(err, contract.ErrInvalid) || calls != 1 || acks != 0 || auth != 0 {
				t.Fatal("an unissued model identity crossed native schema admission", err, calls, acks, auth)
			}
		})
	}
}

// Compact wire schemas constrain declared step identities to the issued set.
// Canonical graph references are validated against those declarations by the
// host before plan acceptance, rather than repeating the entire finite pool in
// every dependency field in the model request.
func TestPlannerCanonicalCrossReferencesRemainHostValidatedAfterWireAdmission(t *testing.T) {
	for _, kind := range []string{"unknown_dependency", "unknown_result", "result_not_dependency"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := selectedPlannerFixture(t)
			before, _ := f.service.Get(context.Background(), f.id)
			args := plannerPlanArguments(f)
			steps := args["steps"].([]map[string]any)
			wantError := contract.ErrPermission
			switch kind {
			case "unknown_dependency":
				steps[1]["depends_on"] = []string{uuid.NewString()}
				wantError = contract.ErrInvalid
			case "unknown_result":
				steps[1]["input"] = contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: uuid.NewString()}}}
			case "result_not_dependency":
				steps[1]["depends_on"] = []string{}
			}
			if !plannerBoundAccepts(t, plannerBoundSchemas(t, before)["propose_plan"], args) {
				t.Fatal("canonical cross-reference test did not reach the host graph boundary")
			}
			var plan contract.Plan
			if json.Unmarshal(factoryJSON(t, args), &plan) != nil {
				t.Fatal("invalid canonical graph fixture")
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("canonical-cross-reference"), Plan: plan}); !errors.Is(err, wantError) {
				t.Fatal("wire-valid cross-reference bypassed host graph/source validation", err)
			}
			after, _ := f.service.Get(context.Background(), f.id)
			if !reflect.DeepEqual(before.Document, after.Document) || len(after.Document.Plans) != 0 || len(after.Document.Delegations) != 0 || after.Document.Task.Usage.Replans != 0 {
				t.Fatal("invalid canonical graph accepted a plan, receipt or execution effect")
			}
		})
	}
}

func TestPlannerNativeCanonicalCrossReferenceFailureMayAcknowledgeButNeverAcceptsPlan(t *testing.T) {
	for _, kind := range []string{"dependency", "result"} {
		t.Run(kind, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				args := plannerPlanArguments(f)
				dependent := map[string]any{"id": plannerStepID(f.id, 1), "role": "fuzzer", "objective": "Inspect a declared dependency result",
					"input": contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: f.steps[0].ID}}}, "depends_on": []string{f.steps[0].ID}, "required": true}
				if kind == "dependency" {
					dependent["depends_on"] = []string{uuid.NewString()}
				} else {
					dependent["input"] = contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: uuid.NewString()}}}
				}
				args["steps"] = append(args["steps"].([]map[string]any), dependent)
				for _, descriptor := range request.Tools {
					if descriptor.Name == "propose_plan" && !plannerBoundAccepts(t, descriptor.InputSchema, args) {
						return nil, errors.New("the canonical reference must reach host validation after schema admission")
					}
				}
				return plannerResponse(t, "propose_plan", args), nil
			}))
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("cross-reference-guidance"), Text: "Inspect the current saved inputs without starting work"}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "cross-reference-host-rejection"})
			view, readErr := f.service.Get(context.Background(), f.id)
			turn := view.Document.PlannerTurns[observed.TurnID]
			if err != nil || readErr != nil || observed.Status != "failed" || observed.Failure == nil || calls.Load() != 3 || children.Load() != 0 ||
				view.Document.Task.PlanVersion != 0 || len(view.Document.Plans) != 0 || len(view.Document.Steps) != 0 || len(view.Document.Delegations) != 0 || view.Document.Task.Usage.Replans != 0 ||
				!view.Document.Messages[0].Applied || len(turn.Decisions) != 3 || !turn.Decisions[0].Acknowledged || turn.PreparedPlanVersion != 0 {
				t.Fatal("host reference rejection acknowledged unconsidered guidance, accepted a plan or started a child", observed, err, readErr, calls.Load(), children.Load())
			}
			for _, receipt := range view.Document.Receipts {
				if receipt.Kind == "plan_accepted" {
					t.Fatal("invalid canonical reference persisted an accepted plan receipt")
				}
			}
		})
	}
}

func TestPlannerIssuedIdentityDoesNotApproveOrAcceptWork(t *testing.T) {
	f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Error("candidate identity checks must not start Planner inference")
		return nil, contract.ErrInvalid
	}))
	view, _ := f.service.Get(context.Background(), f.id)
	issued := bindPlannerSteps(view)
	f.steps[0].ID = issued.NewIDs[0]
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("issued-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := planner.roles.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: issued.NewIDs[0]}); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("an accepted issued identity bypassed separate user Start", err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("issued-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := planner.roles.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: issued.NewIDs[1]}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("an unaccepted candidate identity authorized delegation", err)
	}
	bad := f.steps[0]
	bad.ID, bad.Objective = issued.NewIDs[1], "Inspect a source outside the selected set"
	bad.Input = factoryJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: uuid.NewString()}}})
	plan := contract.Plan{Version: 2, ConstraintsRef: f.constraints, Steps: []contract.Step{f.steps[0], bad}}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("issued-outside-source"), Plan: plan}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("a valid issued step ID bypassed selected-source permission", err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if children.Load() != 0 || len(view.Document.Delegations) != 0 || len(view.Document.Steps) != 1 || view.Document.Task.PlanVersion != 1 || !reflect.DeepEqual(view.Document.Task.InputRefs, []string{selected}) {
		t.Fatal("candidate issuance created effects or partially accepted a denied plan")
	}
}

func TestPlannerNativeReplanUsesSameIssuedPoolAndPreservesExistingIdentity(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	var newID string
	var selected string
	var initialSchema json.RawMessage
	f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		var latest struct {
			Phase  string   `json:"phase"`
			NewIDs []string `json:"new_step_ids"`
		}
		for i := len(request.Messages) - 1; i >= 0; i-- {
			if request.Messages[i].Role == "user" && json.Unmarshal([]byte(request.Messages[i].Content), &latest) == nil && latest.Phase != "" {
				break
			}
		}
		if latest.Phase != "executing" {
			return nil, errors.New("issued execution turn omitted the trusted phase")
		}
		for _, descriptor := range request.Tools {
			if descriptor.Name == "propose_plan" {
				if initialSchema == nil {
					initialSchema = append([]byte{}, descriptor.InputSchema...)
				} else if !reflect.DeepEqual(initialSchema, descriptor.InputSchema) {
					return nil, errors.New("native descriptors changed during one Conductor interaction")
				}
			}
		}
		switch calls.Add(1) {
		case 1:
			if !slices.Contains(latest.NewIDs, newID) || slices.Contains(latest.NewIDs, f.steps[0].ID) {
				return nil, errors.New("boundary confused retained and new candidate identities")
			}
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		case 2:
			args := plannerPlanArguments(f)
			args["version"] = 2
			args["steps"] = append(args["steps"].([]map[string]any), map[string]any{"id": newID, "role": "recon", "objective": "Inspect follow-up coverage using the committed dependency",
				"input": contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: selected}, {Kind: "step_result", StepID: f.steps[0].ID}}}, "depends_on": []string{f.steps[0].ID}, "required": true})
			return plannerResponse(t, "propose_plan", args), nil
		default:
			if slices.Contains(latest.NewIDs, newID) {
				return nil, errors.New("next boundary kept an accepted step in new_step_ids")
			}
			return plannerFinish(t, "The first step completed; the accepted follow-up remains pending."), nil
		}
	}))
	f.steps[0].ID = uuid.NewString()
	view, _ := f.service.Get(context.Background(), f.id)
	// This retained identity deliberately predates the pool. It must survive a
	// native replan unchanged, alongside a fresh host-issued dependent step.
	newID = bindPlannerSteps(view).NewIDs[0]
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("issued-original-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("issued-original-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "issued-same-conductor-replan"})
	view, readErr := f.service.Get(context.Background(), f.id)
	if err != nil || readErr != nil || observed.Status != "completed" || observed.Failure != nil || calls.Load() != 3 || children.Load() != 2 ||
		view.Document.Task.State != contract.Running || view.Document.Task.PlanVersion != 2 || len(view.Document.Steps) != 2 || len(view.Document.Delegations) != 1 ||
		view.Document.Steps[f.steps[0].ID].Status != "completed" || view.Document.Steps[newID].Status != "pending" || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 0 {
		t.Fatal("issued identities broke same-interaction execution/replan ownership", observed, err, readErr, calls.Load(), children.Load())
	}
	resolved, err := f.service.ResolveStepInput(context.Background(), f.id, 2, newID)
	delegation, exists := findDelegation(&view.Document, f.steps[0].ID)
	if err != nil || !exists || len(resolved.Sources) != 2 || resolved.Sources[1].ID != delegation.ID || resolved.Sources[1].Kind != "step_result" {
		t.Fatal("issued graph identity was not resolved to the exact committed dependency", resolved, err)
	}
	contextJSON, err := plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, []contract.Message{})
	var projected struct {
		NewIDs []string `json:"new_step_ids"`
	}
	if err != nil || json.Unmarshal([]byte(contextJSON), &projected) != nil || slices.Contains(projected.NewIDs, newID) || slices.Contains(projected.NewIDs, f.steps[0].ID) || len(projected.NewIDs) != contract.MaxSteps-2 {
		t.Fatal("fresh boundary did not refresh the remaining identity capacity", err, projected)
	}
}

func TestPlannerIssuedStepContextDoesNotPersistCandidateReservations(t *testing.T) {
	view := plannerStepPoolView(uuid.NewString())
	view.Document.Task.DeadlineAt = time.Now().Add(time.Hour)
	raw, err := plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, []contract.Message{})
	var projected struct {
		NewIDs []string `json:"new_step_ids"`
	}
	if err != nil || json.Unmarshal([]byte(raw), &projected) != nil || !slices.Equal(projected.NewIDs, bindPlannerSteps(view).NewIDs) || len(view.Document.Steps) != 0 || len(view.Document.Plans) != 0 || len(view.Document.Delegations) != 0 {
		t.Fatal("task context omitted candidate identities or reserved work while projecting them", err, projected)
	}
}
