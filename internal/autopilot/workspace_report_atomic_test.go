package autopilot

import (
	"context"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

// Completion failure cannot separate a settled turn from its reporting decision.
type workspaceAtomicCompletionStore struct {
	*memoryStore
	mode       string
	failing    atomic.Bool
	attempts   atomic.Int32
	phaseCalls atomic.Int32
}

func (s *workspaceAtomicCompletionStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind == "report_requested" {
		s.phaseCalls.Add(1)
		return contract.Receipt{}, contract.ErrRoleUnavailable
	}
	if write.Receipt.Kind == "planner_completed" {
		s.attempts.Add(1)
		if s.failing.Load() {
			switch s.mode {
			case "noncommit":
				return contract.Receipt{}, contract.ErrRoleUnavailable
			case "cas_exhausted":
				return contract.Receipt{}, contract.ErrConflict
			case "lost_ack":
				r, err := s.memoryStore.Save(ctx, write)
				if err != nil {
					return r, err
				}
				return contract.Receipt{}, contract.ErrRoleUnavailable
			}
		}
	}
	return s.memoryStore.Save(ctx, write)
}

func TestWorkspaceCompletionAndReportIntentRecoverAsOneWrite(t *testing.T) {
	for _, mode := range []string{"noncommit", "cas_exhausted", "lost_ack"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "No useful next work"), nil
			}))
			ctx := context.Background()
			if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			request := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
			accepted, err := f.service.Start(ctx, StartRequest{Command: Command{TaskID: f.id, Key: "atomic-start", ExpectedRevision: request.ExpectedRevision}, PlanVersion: 1, ConstraintsRef: f.constraints})
			if err != nil {
				t.Fatal(err)
			}
			store := &workspaceAtomicCompletionStore{memoryStore: f.store, mode: mode}
			store.failing.Store(true)
			f.service.store = store
			// Use the same interaction key and host binding as the Workspace runner.
			observation, runErr := planner.Run(ctx, PlannerRequest{TaskID: f.id, Key: workspacePlannerKey(f.id, "start/atomic-start"), workspaceExecution: true})
			before, err := f.service.Get(ctx, f.id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "lost_ack" {
				if runErr != nil || observation.Status != "completed" || before.Document.ReportPendingFactsSHA256 != reportFactsSHA(before.Document) {
					t.Fatal("committed completion lost its reporting decision", runErr)
				}
			} else if runErr == nil || !workspacePlannerActive(&before.Document) || before.Document.ReportPendingFactsSHA256 != "" {
				t.Fatal("uncommitted completion produced partial phase state", runErr)
			}
			if mode == "cas_exhausted" && store.attempts.Load() < 8 {
				t.Fatal("fixture did not exhaust completion CAS retries")
			}
			store.failing.Store(false)
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
			result, err := w.Start(ctx, f.id, "atomic-start", request)
			if err != nil || !result.Accepted || result.Receipt == nil || *result.Receipt != *workspaceReceipt(accepted).Receipt {
				t.Fatal("retry changed accepted Start", err)
			}
			after := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			if after.Document.Task.State != contract.Partial || after.Document.Task.ReportRef == "" || calls.Load() != 1 || children.Load() != 0 || store.phaseCalls.Load() != 0 {
				t.Fatal("recovery repeated execution or needed a separate phase write")
			}
		})
	}
}

// Ordinary Planner consumers do not inherit Workspace's reporting policy.
func TestPlannerWithoutWorkspaceBaselineDoesNotChooseReport(t *testing.T) {
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		return plannerFinish(t, "Ordinary interaction finished"), nil
	}))
	ctx := context.Background()
	if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(ctx, StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := planner.Run(ctx, PlannerRequest{TaskID: f.id, Key: "ordinary"}); err != nil {
		t.Fatal(err)
	}
	view, err := f.service.Get(ctx, f.id)
	if err != nil || view.Document.ReportPendingFactsSHA256 != "" {
		t.Fatal("ordinary consumer acquired Workspace phase authority", err)
	}
}

// CAS retries reevaluate the chosen phase against newly committed user facts.
type workspaceCompletionRaceStore struct {
	*memoryStore
	beforeFirst func() error
	first       atomic.Bool
	attempts    atomic.Int32
}

func (s *workspaceCompletionRaceStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind == "planner_completed" {
		s.attempts.Add(1)
		if s.first.CompareAndSwap(false, true) {
			if err := s.beforeFirst(); err != nil {
				return contract.Receipt{}, err
			}
		}
	}
	return s.memoryStore.Save(ctx, write)
}

func TestWorkspaceAtomicCompletionRechecksNewGuidanceAndStop(t *testing.T) {
	for _, change := range []string{"guidance", "applied_guidance", "question", "stop"} {
		t.Run(change, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "No useful next work"), nil
			}))
			ctx := context.Background()
			if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Start(ctx, StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			store := &workspaceCompletionRaceStore{memoryStore: f.store}
			store.beforeFirst = func() error {
				switch change {
				case "guidance", "applied_guidance":
					message, err := f.service.AddMessage(ctx, MessageRequest{Command: f.cmd("fresh-guidance"), Text: "Inspect the next requested input before reporting"})
					if err != nil || change == "guidance" {
						return err
					}
					_, err = f.service.ApplyMessage(ctx, ApplyMessageRequest{Command: f.cmd("applied-guidance"), MessageID: message.EntityID})
					return err
				case "question":
					_, err := f.service.AskQuestion(ctx, MessageRequest{Command: f.cmd("fresh-question"), Text: "Which input should be inspected next?"})
					return err
				case "stop":
					_, err := f.service.Stop(ctx, f.cmd("fresh-stop"))
					return err
				}
				return nil
			}
			f.service.store = store
			_, _ = planner.Run(ctx, PlannerRequest{TaskID: f.id, Key: "workspace-race", workspaceExecution: true})
			view, err := f.service.Get(ctx, f.id)
			if err != nil || store.attempts.Load() < 2 || calls.Load() != 1 || view.Document.ReportPendingFactsSHA256 != "" {
				t.Fatal("completion retry retained stale reporting authority", err, store.attempts.Load(), calls.Load())
			}
		})
	}
}
