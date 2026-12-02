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

// This store intervenes only after the successful SDK preparation callback and
// the first completion-domain check. Its failed CAS then forces the production
// metadata retry to validate the proof against current authority again.
type plannerPreparedCompletionStore struct {
	*memoryStore
	beforeFirstCompletion func() error
	intercepted           atomic.Bool
	completionWrites      atomic.Int32
	firstWasPrepared      atomic.Bool
	firstConflicted       atomic.Bool
	hookErr               error
}

func (s *plannerPreparedCompletionStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind != "planner_completed" {
		return s.memoryStore.Save(ctx, write)
	}
	s.completionWrites.Add(1)
	if !s.intercepted.CompareAndSwap(false, true) {
		return s.memoryStore.Save(ctx, write)
	}
	for _, turn := range write.Document.PlannerTurns {
		if turn.Status == "completed" && turn.PreparedPlanVersion == 1 && turn.Reply == preparedHostReply && turn.Failure == nil {
			s.firstWasPrepared.Store(true)
		}
	}
	if s.hookErr = s.beforeFirstCompletion(); s.hookErr != nil {
		return contract.Receipt{}, s.hookErr
	}
	receipt, err := s.memoryStore.Save(ctx, write)
	s.firstConflicted.Store(errors.Is(err, contract.ErrConflict))
	return receipt, err
}

func TestPlannerPreparedCompletionCASRetryRevalidatesCurrentAuthority(t *testing.T) {
	for _, mode := range []string{"new_message", "revised_goal", "changed_input", "cancelled_work"} {
		t.Run(mode, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) != 1 {
					return nil, errors.New("completion metadata retry repeated model inference")
				}
				return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
			}))
			other, err := f.service.GetSnapshot(context.Background(), f.id, selected)
			if err != nil {
				t.Fatal(err)
			}
			other.ID = uuid.NewString()
			if err := f.service.PutSnapshot(context.Background(), *other); err != nil {
				t.Fatal(err)
			}
			store := &plannerPreparedCompletionStore{memoryStore: f.store}
			store.beforeFirstCompletion = func() error {
				switch mode {
				case "new_message":
					_, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("completion-race-message"), Text: "Consider this guidance before declaring the plan ready for Start."})
					return err
				case "revised_goal":
					_, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("completion-race-goal"), Goal: "Inspect the newly revised saved-input objective", Reason: "Explicit user goal changed after the preparation callback"})
					return err
				case "changed_input":
					_, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("completion-race-selection"), InputRefs: []string{other.ID}, ConstraintsRef: f.constraints})
					return err
				case "cancelled_work":
					f.service.cancelTask(f.id)
					// The same persisted revision conflict also forces cancellation
					// to be rechecked inside the second completion closure.
					_, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("completion-race-cancel-message"), Text: "This task needs fresh guidance after the interrupted planning work."})
					return err
				}
				return errors.New("unknown completion-race fixture mode")
			}
			f.service.store = store
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "prepared-completion-cas"})
			preparedCollectorExited(t, f)
			wantStatus := "failed"
			if mode == "cancelled_work" {
				wantStatus = "interrupted"
			}
			if err != nil || observed.Status != wantStatus || observed.Failure == nil || observed.Reply != "" || calls.Load() != 1 || children.Load() != 0 {
				t.Fatal("completion retry promoted stale preparation or repeated inference", observed, err, calls.Load(), children.Load())
			}
			if store.hookErr != nil || !store.firstWasPrepared.Load() || !store.firstConflicted.Load() || store.completionWrites.Load() < 2 {
				t.Fatal("fixture did not cross the successful-callback/failed-completion-CAS boundary", store.hookErr, store.firstWasPrepared.Load(), store.firstConflicted.Load(), store.completionWrites.Load())
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			turn := view.Document.PlannerTurns[observed.TurnID]
			if turn.Status != wantStatus || turn.PreparedPlanVersion != 0 || len(view.Document.Plans) != 1 || view.Document.Task.PlanVersion != 1 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("metadata retry lost the plan history or retained invalid prepared authority", turn, view.Document.Task)
			}
			if mode == "new_message" || mode == "cancelled_work" {
				if len(view.Document.Messages) != 1 || view.Document.Messages[0].Applied {
					t.Fatal("completion retry acknowledged guidance no model had seen", view.Document.Messages)
				}
			}
			if mode == "revised_goal" && view.Document.Task.GoalVersion != 2 {
				t.Fatal("completion retry erased the trusted goal revision", view.Document.Task)
			}
			if mode == "changed_input" && (len(view.Document.Task.InputRefs) != 1 || view.Document.Task.InputRefs[0] != other.ID) {
				t.Fatal("completion retry restored stale input authority", view.Document.Task.InputRefs)
			}
		})
	}
}
