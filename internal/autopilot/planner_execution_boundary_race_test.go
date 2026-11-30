package autopilot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

// Publish a real trusted change after the decision's CAS but before boundary's
// next read. This tests the outbound inference fence, before response/ACK guards
// could reject a model action made from inconsistent trusted observations.
type plannerExecutionBoundaryRaceStore struct {
	*memoryStore
	afterDecision func() error
	fired         atomic.Bool
	hookErr       error
}

func (s *plannerExecutionBoundaryRaceStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	receipt, err := s.memoryStore.Save(ctx, write)
	if err == nil && write.Receipt.Kind == "planner_decision_opened" && s.fired.CompareAndSwap(false, true) {
		s.hookErr = s.afterDecision()
		if s.hookErr != nil {
			return contract.Receipt{}, s.hookErr
		}
	}
	return receipt, err
}

func TestPlannerExecutionBoundaryRejectsChangedDecisionBeforeProvider(t *testing.T) {
	for _, mode := range []string{"plan", "goal", "input", "stop_latch"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return nil, errors.New("inconsistent decision and current context reached the provider")
			}))
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("boundary-original-plan"), Plan: strictPlannerPlan(f)}); err != nil {
				t.Fatal(err)
			}
			// Input selection is a pre-Start command. The other cases exercise
			// execution-mode boundaries, which also carry saved candidate IDs.
			if mode != "input" {
				if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("boundary-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
					t.Fatal(err)
				}
			}
			guidance, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("boundary-pending-guidance"), Text: "Keep this guidance pending until the model sees a consistent decision."})
			if err != nil {
				t.Fatal(err)
			}
			other, err := f.service.GetSnapshot(context.Background(), f.id, selected)
			if err != nil {
				t.Fatal(err)
			}
			other.ID = uuid.NewString()
			if err := f.service.PutSnapshot(context.Background(), *other); err != nil {
				t.Fatal(err)
			}
			newStep := f.steps[0]
			newStep.ID, newStep.Objective = uuid.NewString(), "Inspect another accepted aspect of the selected input"
			store := &plannerExecutionBoundaryRaceStore{memoryStore: f.store}
			store.afterDecision = func() error {
				switch mode {
				case "plan":
					_, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("boundary-new-plan"), Plan: contract.Plan{Version: 2, ConstraintsRef: f.constraints, Steps: []contract.Step{f.steps[0], newStep}}})
					return err
				case "goal":
					_, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("boundary-new-goal"), Goal: "Inspect the newly revised selected-input objective", Reason: "Trusted user update after decision acceptance"})
					return err
				case "input":
					_, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("boundary-new-input"), InputRefs: []string{other.ID}, ConstraintsRef: f.constraints})
					return err
				case "stop_latch":
					// The independent durable fence can precede root cancellation
					// and journal repair; no cancellation shortcut masks this race.
					return f.store.RequestStop(context.Background(), f.id)
				}
				return errors.New("unknown boundary race")
			}
			f.service.store = store
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "changed-decision-" + mode})
			preparedCollectorExited(t, f)
			if err != nil || observed.Status == "completed" || !store.fired.Load() || store.hookErr != nil || calls.Load() != 0 || children.Load() != 0 {
				t.Fatal("changed decision dispatched inference or failed to exercise its trusted update", observed, err, store.fired.Load(), store.hookErr, calls.Load(), children.Load())
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			turn := view.Document.PlannerTurns[observed.TurnID]
			if len(turn.Decisions) != 1 || turn.Decisions[0].Acknowledged || turn.Decisions[0].PlanVersion != 1 || len(turn.Decisions[0].MessageIDs) != 1 || turn.Decisions[0].MessageIDs[0] != guidance.EntityID {
				t.Fatal("stale boundary acknowledged guidance or replaced its accepted decision", turn)
			}
			pending := false
			for _, message := range view.Document.Messages {
				if message.ID == guidance.EntityID {
					pending = !message.Applied
				}
			}
			if !pending || len(view.Document.Delegations) != 0 || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 || view.Document.Task.Usage.ChildLaunches != 0 || view.Document.Task.ReportRef != "" {
				t.Fatal("stale candidate IDs caused acknowledgement or owned effects", view.Document.Task, view.Document.Delegations, pending)
			}
			switch mode {
			case "plan":
				if view.Document.Task.PlanVersion != 2 || len(view.Document.Plans) != 2 || view.Document.Steps[newStep.ID].ID != newStep.ID {
					t.Fatal("new plan did not precede the boundary's refreshed read", view.Document.Plans)
				}
			case "goal":
				if view.Document.Task.GoalVersion != turn.Decisions[0].GoalVersion+1 {
					t.Fatal("new goal did not precede the boundary's refreshed read", view.Document.Task)
				}
			case "input":
				if len(view.Document.Task.InputRefs) != 1 || view.Document.Task.InputRefs[0] != other.ID || view.Document.Task.State != contract.Planning {
					t.Fatal("new selection did not precede the boundary's refreshed read", view.Document.Task)
				}
			case "stop_latch":
				if !view.StopRequested || observed.Status != "interrupted" {
					t.Fatal("independent Stop lost priority before provider dispatch", view, observed)
				}
			}
		})
	}
}
