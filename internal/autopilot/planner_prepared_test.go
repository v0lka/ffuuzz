package autopilot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

const preparedHostReply = "Plan prepared. Waiting for your Start."

type plannerPreparedStore struct {
	*memoryStore
	planSaves atomic.Int32
	afterPlan func(context.Context, contract.Write, contract.Receipt) (contract.Receipt, error)
	read      func(context.Context, string) (*contract.View, error)
}

func (s *plannerPreparedStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	receipt, err := s.memoryStore.Save(ctx, write)
	if err == nil && write.Receipt.Kind == "plan_accepted" {
		s.planSaves.Add(1)
		if s.afterPlan != nil {
			return s.afterPlan(ctx, write, receipt)
		}
	}
	return receipt, err
}

func (s *plannerPreparedStore) Get(ctx context.Context, id string) (*contract.View, error) {
	if s.read != nil {
		return s.read(ctx, id)
	}
	return s.memoryStore.Get(ctx, id)
}

func preparedCollectorExited(t *testing.T, f fixture) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.service.mu.Lock()
		active := f.service.plannerRuns[f.id] != nil
		f.service.mu.Unlock()
		if !active {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("Planner collector did not exit")
}

func TestPlannerPreparedCommitsOneProposalWithoutAnotherInferenceOrFinish(t *testing.T) {
	for _, steps := range []int{1, 12} {
		t.Run(fmt.Sprint(steps), func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) != 1 {
					return nil, errors.New("valid preparation requested an unnecessary second inference")
				}
				if err := nativePlannerPhaseRequest(request, "planning", false); err != nil {
					return nil, err
				}
				return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
			}))
			planner.options.MaxSteps = steps
			request := PlannerRequest{TaskID: f.id, Key: "one-proposal"} // Also covers non-PlanningOnly wakes.
			observed, err := planner.Run(context.Background(), request)
			if err != nil || observed.Status != "completed" || observed.Failure != nil || observed.Reply != preparedHostReply || calls.Load() != 1 || childCalls.Load() != 0 {
				t.Fatal("saved valid proposal did not finish its planning phase", observed, err, calls.Load(), childCalls.Load())
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || view.Document.Task.State != contract.Ready || view.Document.Task.PlanVersion != 1 || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 1 || !view.Document.Task.StartedAt.IsZero() || view.Document.Task.ApprovedConstraintsRef != "" || len(view.Document.Delegations) != 0 || len(view.Document.Plans) != 1 || view.Document.Task.ReportRef != "" {
				t.Fatal("prepared phase granted execution or task-completion authority", view, err)
			}
			repeated, err := planner.Run(context.Background(), request)
			if err != nil || repeated != observed || calls.Load() != 1 {
				t.Fatal("observing prepared turn repeated model work", repeated, err, calls.Load())
			}
		})
	}
}

func TestPlannerPreparedDoesNotShortcutAnExistingReadyPlan(t *testing.T) {
	for _, reply := range []string{"plaintext", "finish"} {
		t.Run(reply, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				if err := nativePlannerPhaseRequest(request, "awaiting_user_start", false); err != nil {
					return nil, err
				}
				if reply == "finish" {
					return plannerFinish(t, "The saved plan is unchanged; this new guidance was considered."), nil
				}
				return &spark.ChatResponse{Model: "fixture", StopReason: "end_turn", Message: spark.Message{Role: "assistant", Content: "The old plan is ready."}}, nil
			}))
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("existing-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("guidance"), Text: "Consider this new guidance without reproposing the saved plan."}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "existing-ready"})
			if err != nil || observed.Reply == preparedHostReply || calls.Load() != 1 || children.Load() != 0 {
				t.Fatal("an old ready state substituted for this turn's own plan commit", observed, err, calls.Load(), children.Load())
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 0 {
				t.Fatal("old Ready state created a new durable prepared-plan outcome")
			}
			if reply == "plaintext" {
				if observed.Status != "failed" || observed.Failure == nil || view.Document.Messages[0].Applied {
					t.Fatal("implicit plaintext finish was accepted without a new prepared outcome", observed, view.Document.Messages)
				}
			} else if observed.Status != "completed" || observed.Failure != nil || !view.Document.Messages[0].Applied {
				t.Fatal("ordinary explicit finish stopped working for existing plans", observed, view.Document.Messages)
			}
		})
	}
}

func TestPlannerPreparedUnknownPlanCommitUsesOnlyExactReadbackWithoutInferenceRetry(t *testing.T) {
	for _, mode := range []string{"exact_lost_ack", "not_committed", "unreadable_commit", "missing_receipt"} {
		t.Run(mode, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) != 1 {
					return nil, errors.New("uncertain metadata persistence repeated inference")
				}
				return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
			}))
			var unreadable atomic.Bool
			store := &plannerPreparedStore{memoryStore: f.store}
			store.afterPlan = func(_ context.Context, write contract.Write, receipt contract.Receipt) (contract.Receipt, error) {
				if mode == "unreadable_commit" {
					unreadable.Store(true)
				}
				if mode == "missing_receipt" {
					f.store.mu.Lock()
					v := f.store.docs[f.id]
					delete(v.Document.Receipts, write.Receipt.KeyHash)
					f.store.docs[f.id] = v
					f.store.mu.Unlock()
				}
				return contract.Receipt{}, errors.New("PRIVATE plan acknowledgement unavailable")
			}
			store.read = func(ctx context.Context, id string) (*contract.View, error) {
				if unreadable.Load() {
					return nil, errors.New("PRIVATE committed plan readback unavailable")
				}
				return f.store.Get(ctx, id)
			}
			if mode == "not_committed" {
				// Preserve a normal store for all other command kinds, but deny
				// the proposal before any receipt/plan can become authoritative.
				f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
					if write.Receipt.Kind == "plan_accepted" {
						return contract.Receipt{}, errors.New("PRIVATE plan delivery outcome unavailable")
					}
					return f.store.Save(ctx, write)
				}}
			} else {
				f.service.store = store
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "uncertain-plan"})
			if mode == "exact_lost_ack" {
				if err != nil || observed.Status != "completed" || observed.Reply != preparedHostReply || observed.Failure != nil {
					t.Fatal("exact saved receipt could not confirm its original proposal", observed, err)
				}
			} else if observed.Status == "completed" || observed.Reply == preparedHostReply {
				t.Fatal("unconfirmed proposal became a prepared outcome", observed, err)
			}
			preparedCollectorExited(t, f)
			if calls.Load() != 1 || children.Load() != 0 || strings.Contains(observed.Reply, "PRIVATE") || err != nil && strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("uncertainty repeated inference or exposed storage details", observed, err, calls.Load(), children.Load())
			}
			view, rawErr := f.store.Get(context.Background(), f.id)
			if rawErr != nil {
				t.Fatal(rawErr)
			}
			if mode == "not_committed" && len(view.Document.Plans) != 0 || mode != "not_committed" && len(view.Document.Plans) != 1 {
				t.Fatal("test did not retain its known/unknown commit distinction", view.Document.Plans)
			}
		})
	}
}

func TestPlannerPreparedStopAndRootCancellationAfterCommitTakePriority(t *testing.T) {
	for _, mode := range []string{"stop", "root_cancel", "ownership"} {
		t.Run(mode, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) != 1 {
					return nil, errors.New("interrupted preparation repeated model work")
				}
				return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
			}))
			var ownerLost atomic.Bool
			f.service.owner = func(context.Context) error {
				if ownerLost.Load() {
					return contract.ErrOwnership
				}
				return nil
			}
			store := &plannerPreparedStore{memoryStore: f.store}
			store.afterPlan = func(_ context.Context, _ contract.Write, receipt contract.Receipt) (contract.Receipt, error) {
				switch mode {
				case "stop":
					stopped, err := f.service.Stop(context.Background(), Command{TaskID: f.id, Key: "stop-after-plan"})
					if err != nil || !stopped.Accepted {
						return contract.Receipt{}, errors.New("test could not accept Stop after the plan commit")
					}
				case "root_cancel":
					f.service.cancelTask(f.id)
				case "ownership":
					ownerLost.Store(true)
				}
				return receipt, nil
			}
			f.service.store = store
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "interrupted-plan"})
			preparedCollectorExited(t, f)
			if observed.Status == "completed" || observed.Reply == preparedHostReply || calls.Load() != 1 || children.Load() != 0 {
				t.Fatal("interrupted worker announced prepared success", observed, err, calls.Load(), children.Load())
			}
			view, rawErr := f.store.Get(context.Background(), f.id)
			if rawErr != nil || len(view.Document.Plans) != 1 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("interrupting preparation erased committed history or granted Start", view, rawErr)
			}
			if mode != "ownership" && (err != nil || observed.Status != "interrupted" || observed.Failure == nil) {
				t.Fatal("task cancellation lost its interrupted turn classification", observed, err)
			}
			if mode == "stop" && !view.StopRequested {
				t.Fatal("Stop acknowledgement disappeared from saved task")
			}
		})
	}
}

func TestPlannerPreparedRejectsChangedGoalInputConstraintsAndTurnClaim(t *testing.T) {
	for _, mode := range []string{"goal", "input", "constraints", "claim"} {
		t.Run(mode, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) != 1 {
					return nil, errors.New("changed preparation authority repeated inference")
				}
				return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
			}))
			otherPolicy := addPolicy(t, f, fixturePolicy)
			original, err := f.service.GetSnapshot(context.Background(), f.id, selected)
			if err != nil {
				t.Fatal(err)
			}
			original.ID = uuid.NewString()
			if err := f.service.PutSnapshot(context.Background(), *original); err != nil {
				t.Fatal(err)
			}
			store := &plannerPreparedStore{memoryStore: f.store}
			store.afterPlan = func(_ context.Context, _ contract.Write, receipt contract.Receipt) (contract.Receipt, error) {
				var err error
				switch mode {
				case "goal":
					_, err = f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("revised-goal"), Goal: "Inspect the updated saved-input objective", Reason: "Explicit new user objective arrived after proposal commit"})
				case "input":
					_, err = f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("changed-input"), InputRefs: []string{original.ID}, ConstraintsRef: f.constraints})
				case "constraints":
					_, err = f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("changed-policy"), InputRefs: []string{selected}, ConstraintsRef: otherPolicy})
				case "claim":
					f.store.mu.Lock()
					view := f.store.docs[f.id]
					for id, turn := range view.Document.PlannerTurns {
						if turn.Status == "running" {
							turn.ClaimID = uuid.NewString()
							view.Document.PlannerTurns[id] = turn
						}
					}
					f.store.docs[f.id] = view
					f.store.mu.Unlock()
				}
				return receipt, err
			}
			f.service.store = store
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "changed-proposal-authority"})
			preparedCollectorExited(t, f)
			if observed.Status == "completed" || observed.Reply == preparedHostReply || calls.Load() != 1 || children.Load() != 0 {
				t.Fatal("stale proposal proof became a prepared outcome", observed, err, calls.Load(), children.Load())
			}
			view, rawErr := f.store.Get(context.Background(), f.id)
			if rawErr != nil || len(view.Document.Plans) != 1 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("changed authority erased proposal history or accepted Start", view, rawErr)
			}
		})
	}
}

func TestPlannerPreparedLateGuidanceRemainsUnappliedAndFencesStart(t *testing.T) {
	const late = "Review this new guidance before the user approves Start."
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) == 1 {
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		}
		if !nativePlannerPhaseContains(request, late) {
			return nil, errors.New("late guidance was not delivered in the next explicit interaction")
		}
		return plannerFinish(t, "The late guidance is considered; the saved plan still awaits Start."), nil
	}))
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("old-guidance"), Text: "Prepare one saved-input plan."}); err != nil {
		t.Fatal(err)
	}
	store := &plannerPreparedStore{memoryStore: f.store}
	store.afterPlan = func(_ context.Context, _ contract.Write, receipt contract.Receipt) (contract.Receipt, error) {
		_, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("late-guidance"), Text: late})
		return receipt, err
	}
	f.service.store = store
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "proposal-before-guidance"})
	if err != nil || observed.Status == "completed" || observed.Reply == preparedHostReply || calls.Load() != 1 || children.Load() != 0 {
		t.Fatal("late guidance was bypassed by a prepared shortcut", observed, err, calls.Load(), children.Load())
	}
	preparedCollectorExited(t, f)
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.Messages) != 2 || !view.Document.Messages[0].Applied || view.Document.Messages[1].Applied || len(view.Document.Plans) != 1 {
		t.Fatal("old/new guidance acknowledgement boundaries were lost", view.Document)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("stale-guidance-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("Start approved a plan with unprocessed newer guidance", err)
	}
	resumed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "explicit-late-guidance"})
	if err != nil || resumed.Status != "completed" || resumed.Reply == preparedHostReply || calls.Load() != 2 {
		t.Fatal("new explicit interaction did not consume pending guidance normally", resumed, err, calls.Load())
	}
	preparedCollectorExited(t, f)
	view, _ = f.service.Get(context.Background(), f.id)
	if !view.Document.Messages[1].Applied || !view.Document.Task.StartedAt.IsZero() {
		t.Fatal("processing late guidance implicitly accepted Start", view.Document.Task, view.Document.Messages)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("fresh-guidance-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal("the user could not approve the now-current saved plan", err)
	}
}

func TestPlannerPreparedLateGuidanceBeforePlanCASPreventsStaleAdmission(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) != 1 {
			return nil, errors.New("proposal CAS conflict repeated model inference")
		}
		return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
	}))
	var changed atomic.Bool
	f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
		if write.Receipt.Kind == "plan_accepted" && changed.CompareAndSwap(false, true) {
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("late-before-cas"), Text: "New guidance arrived after the decision but before plan admission."}); err != nil {
				return contract.Receipt{}, err
			}
		}
		return f.store.Save(ctx, write)
	}}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "stale-plan-cas"})
	if err != nil || observed.Status != "failed" || observed.Reply == preparedHostReply || calls.Load() != 1 || children.Load() != 0 || !changed.Load() {
		t.Fatal("stale proposal bypassed current message/CAS admission", observed, err, calls.Load(), children.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.Plans) != 0 || view.Document.Task.PlanVersion != 0 || len(view.Document.Messages) != 1 || view.Document.Messages[0].Applied || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 0 {
		t.Fatal("CAS retry admitted stale model output or acknowledged unseen guidance", view.Document)
	}
}

func TestPlannerPreparedPostStartReplanDoesNotEndExecutingInteraction(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		if err := nativePlannerPhaseRequest(request, "executing", true); err != nil {
			return nil, err
		}
		if calls.Add(1) == 1 {
			return plannerResponse(t, "propose_plan", plannerAdditionalWorkArguments(f)), nil
		}
		if !nativePlannerPhaseContains(request, `"requires_user_start":false`) {
			return nil, errors.New("post-Start replan incorrectly requested another initial Start")
		}
		return plannerFinish(t, "The executing task was replanned; its goal remains incomplete."), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "execution-replan"})
	if err != nil || observed.Status != "completed" || observed.Reply == preparedHostReply || calls.Load() != 2 || children.Load() != 0 {
		t.Fatal("post-Start replan used the pre-Start prepared shortcut", observed, err, calls.Load(), children.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.State != contract.Running || view.Document.Task.PlanVersion != 2 || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 0 || view.Document.Task.ApprovedConstraintsRef != f.constraints || view.Document.Task.StartedAt.IsZero() || view.Document.Task.ReportRef != "" {
		t.Fatal("post-Start replan reset execution authority or completed the task", view.Document.Task)
	}
	if len(view.Document.Plans[1].Steps) != 2 || view.Document.Plans[1].Steps[0].ID != f.steps[0].ID || view.Document.Plans[1].Steps[1].ID != plannerStepID(f.id, 1) || !view.Document.Plans[1].Steps[0].Required || !view.Document.Plans[1].Steps[1].Required {
		t.Fatal("legitimate replan lost the accepted obligation or its additional issued work", view.Document.Plans[1])
	}
}
