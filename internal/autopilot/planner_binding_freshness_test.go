package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func plannerBindingRequestReferences(request spark.ChatRequest, input, oldInput, constraints, oldConstraints string) error {
	for _, field := range []struct{ tool, property, current, previous string }{
		{"inspect_inputs", "snapshot_id", input, oldInput},
		{"propose_plan", "constraints_ref", constraints, oldConstraints},
	} {
		found := false
		for _, tool := range request.Tools {
			if tool.Name != field.tool {
				continue
			}
			found = true
			var descriptor struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if json.Unmarshal(tool.InputSchema, &descriptor) != nil || len(descriptor.Properties[field.property]) == 0 {
				return fmt.Errorf("missing native %s.%s binding schema", field.tool, field.property)
			}
			// CompileToolSchema intentionally accepts object-root tool schemas;
			// preserve that boundary while validating one advertised property.
			raw, err := json.Marshal(map[string]any{"type": "object", "properties": map[string]json.RawMessage{"value": descriptor.Properties[field.property]}, "required": []string{"value"}, "additionalProperties": false})
			if err != nil {
				return err
			}
			schema, _, err := roles.CompileToolSchema(raw)
			if err != nil {
				return err
			}
			if schema.Validate(map[string]any{"value": field.current}) != nil || field.previous != "" && field.previous != field.current && schema.Validate(map[string]any{"value": field.previous}) == nil {
				return fmt.Errorf("native %s.%s schema did not bind exactly the current reference", field.tool, field.property)
			}
		}
		if !found {
			return fmt.Errorf("missing native %s tool", field.tool)
		}
	}
	return nil
}

// Change authority only after the first decision was acknowledged, on the
// read used to authorize its harmless get_task_context action. The next model
// boundary must fail rather than combining fresh context with fixed old enums.
type plannerBindingFreshnessStore struct {
	*memoryStore
	afterAcknowledgedRead func() error
	fired                 atomic.Bool
	hookErr               error
}

func (s *plannerBindingFreshnessStore) Get(ctx context.Context, id string) (*contract.View, error) {
	view, err := s.memoryStore.Get(ctx, id)
	if err != nil {
		return view, err
	}
	for _, turn := range view.Document.PlannerTurns {
		if turn.Status == "running" && len(turn.Decisions) == 1 && turn.Decisions[0].Acknowledged && s.fired.CompareAndSwap(false, true) {
			s.hookErr = s.afterAcknowledgedRead()
			if s.hookErr != nil {
				return nil, s.hookErr
			}
		}
	}
	return view, nil
}

func TestPlannerFixedBindingChangeBetweenDecisionsRequiresFreshInteraction(t *testing.T) {
	for _, mode := range []string{"selected_inputs", "approved_constraints"} {
		t.Run(mode, func(t *testing.T) {
			var f fixture
			var input, policy, freshInput, freshPolicy string
			var calls atomic.Int32
			f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				call := calls.Add(1)
				if call == 1 {
					if err := plannerBindingRequestReferences(request, input, freshInput, policy, freshPolicy); err != nil {
						return nil, err
					}
					return plannerResponse(t, "get_task_context", map[string]int{"offset": 0, "limit": 1}), nil
				}
				if call != 2 {
					return nil, errors.New("binding changes caused unexpected inference")
				}
				if err := plannerBindingRequestReferences(request, freshInput, input, freshPolicy, policy); err != nil {
					return nil, err
				}
				return plannerFinish(t, "The current references and retained guidance were considered."), nil
			}))
			input, policy = selected, f.constraints
			freshInput, freshPolicy = input, policy
			if mode == "selected_inputs" {
				other, err := f.service.GetSnapshot(context.Background(), f.id, input)
				if err != nil {
					t.Fatal(err)
				}
				other.ID = uuid.NewString()
				freshInput = other.ID
				if err := f.service.PutSnapshot(context.Background(), *other); err != nil {
					t.Fatal(err)
				}
			} else {
				policySnapshot, err := f.service.GetSnapshot(context.Background(), f.id, policy)
				if err != nil {
					t.Fatal(err)
				}
				policySnapshot.ID = uuid.NewString()
				freshPolicy = policySnapshot.ID
				if err := f.service.PutSnapshot(context.Background(), *policySnapshot); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("binding-plan"), Plan: strictPlannerPlan(f)}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("binding-start"), PlanVersion: 1, ConstraintsRef: policy}); err != nil {
					t.Fatal(err)
				}
			}
			const lateGuidance = "Use the updated references on a fresh interaction."
			var messageID string
			store := &plannerBindingFreshnessStore{memoryStore: f.store}
			store.afterAcknowledgedRead = func() error {
				var err error
				if mode == "selected_inputs" {
					_, err = f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("binding-change-input"), InputRefs: []string{freshInput}, ConstraintsRef: policy})
				} else {
					view, readErr := f.service.Get(context.Background(), f.id)
					if readErr != nil {
						return readErr
					}
					_, err = f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("binding-change-approval"), ConstraintsRef: freshPolicy, Limits: view.Document.Task.Limits})
				}
				if err != nil {
					return err
				}
				message, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("binding-new-guidance"), Text: lateGuidance})
				messageID = message.EntityID
				return err
			}
			f.service.store = store
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "fixed-binding-change"})
			preparedCollectorExited(t, f)
			if err != nil || observed.Status != "failed" || calls.Load() != 1 || children.Load() != 0 || !store.fired.Load() || store.hookErr != nil {
				t.Fatal("changed fixed binding reached another model decision", observed, err, calls.Load(), children.Load(), store.hookErr)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			turn := view.Document.PlannerTurns[observed.TurnID]
			if len(turn.Decisions) != 1 || !turn.Decisions[0].Acknowledged || !workspaceUnappliedMessages(&view.Document) || len(view.Document.Delegations) != 0 || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 || view.Document.Task.Usage.ChildLaunches != 0 {
				t.Fatal("binding fence acknowledged new guidance or dispatched effects", turn, view.Document.Task)
			}
			fresh, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "fresh-fixed-binding"})
			preparedCollectorExited(t, f)
			if err != nil || fresh.Status != "completed" || fresh.TurnID == observed.TurnID || calls.Load() != 2 || children.Load() != 0 {
				t.Fatal("fresh interaction did not rebuild fixed reference enums", fresh, err, calls.Load(), children.Load())
			}
			view, err = f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			applied := false
			for _, message := range view.Document.Messages {
				applied = applied || message.ID == messageID && message.Text == lateGuidance && message.Applied
			}
			if !applied || workspaceUnappliedMessages(&view.Document) || len(view.Document.Delegations) != 0 {
				t.Fatal("fresh consistent decision lost pending guidance", view.Document.Messages)
			}
		})
	}
}

func TestPlannerFixedBindingAllowsOrdinaryPostStartReplan(t *testing.T) {
	var f fixture
	var input, policy string
	var calls atomic.Int32
	f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		if err := plannerBindingRequestReferences(request, input, "", policy, ""); err != nil {
			return nil, err
		}
		switch calls.Add(1) {
		case 1:
			return plannerResponse(t, "propose_plan", plannerAdditionalWorkArguments(f)), nil
		case 2:
			freshPlan := false
			for _, message := range request.Messages {
				freshPlan = freshPlan || message.Role == "user" && strings.Contains(message.Content, `"current_plan_version":2`)
			}
			if !freshPlan {
				return nil, errors.New("unchanged binding did not refresh accepted plan version")
			}
			return plannerFinish(t, "The unchanged references support the accepted revised plan."), nil
		default:
			return nil, errors.New("ordinary replan repeated model work")
		}
	}))
	input, policy = selected, f.constraints
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("stable-binding-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("stable-binding-start"), PlanVersion: 1, ConstraintsRef: policy}); err != nil {
		t.Fatal(err)
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "stable-binding-replan"})
	if err != nil || observed.Status != "completed" || calls.Load() != 2 || children.Load() != 0 {
		t.Fatal("fixed reference binding blocked an ordinary accepted replan", observed, err, calls.Load(), children.Load())
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || view.Document.Task.PlanVersion != 2 || len(view.Document.Plans) != 2 || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 0 || len(view.Document.Delegations) != 0 {
		t.Fatal("ordinary replan changed references, preparation mode or effects", view, err)
	}
	if len(view.Document.Plans[1].Steps) != 2 || view.Document.Plans[1].Steps[0].ID != f.steps[0].ID || view.Document.Plans[1].Steps[1].ID != plannerStepID(f.id, 1) || !view.Document.Plans[1].Steps[0].Required || !view.Document.Plans[1].Steps[1].Required {
		t.Fatal("ordinary replan did not preserve required work and add its new issued step", view.Document.Plans[1])
	}
	turn := view.Document.PlannerTurns[observed.TurnID]
	if len(turn.Decisions) != 2 || !turn.Decisions[0].Acknowledged || !turn.Decisions[1].Acknowledged || turn.Decisions[0].PlanVersion != 1 || turn.Decisions[1].PlanVersion != 2 {
		t.Fatal("replan lost its distinct acknowledged decision versions", turn)
	}
}
