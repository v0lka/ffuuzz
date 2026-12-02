package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

// Fail the orchestration read after a committed turn, without disturbing the
// Planner's own acceptance/collection reads or the observing test client.
type workspaceResumeReadFailure struct {
	*memoryStore
	afterTurns int
	fail       atomic.Bool
	failures   atomic.Int32
}

func (s *workspaceResumeReadFailure) Get(ctx context.Context, id string) (*contract.View, error) {
	view, err := s.memoryStore.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	pc, _, _, ok := runtime.Caller(2)
	if !ok || !strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".(*Workspace).runTask") {
		return view, nil
	}
	completed := 0
	for _, turn := range view.Document.PlannerTurns {
		if turn.Status == "completed" {
			completed++
		}
	}
	if completed >= s.afterTurns && s.fail.Load() {
		s.failures.Add(1)
		return nil, errors.New("temporary workspace read failure")
	}
	return view, nil
}

func workspacePausedContinuation(t *testing.T, afterTurns int) (fixture, *Workspace, *workspaceResumeReadFailure, *atomic.Int32, *atomic.Int32, contract.AutopilotStartRequest, contract.AutopilotCommandResult) {
	t.Helper()
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		n := calls.Add(1)
		if n == 1 || n == 3 {
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[(n-1)/2].ID}), nil
		}
		return plannerFinish(t, "Selected work inspected"), nil
	}))
	for i := 1; i < 3; i++ {
		step := f.steps[0]
		step.ID = plannerStepID(f.id, i)
		step.DependsOn = []string{f.steps[i-1].ID}
		step.Objective = "Inspect additional selected operation"
		f.steps = append(f.steps, step)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	store := &workspaceResumeReadFailure{memoryStore: f.store, afterTurns: afterTurns}
	store.fail.Store(true)
	f.service.store = store
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	req := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	accepted, err := w.Start(context.Background(), f.id, "resume-start", req)
	if err != nil || !accepted.Accepted {
		t.Fatal(accepted, err)
	}
	workspaceAwait(t, f, func(v *contract.View) bool {
		w.runnerMu.Lock()
		defer w.runnerMu.Unlock()
		return store.failures.Load() > 0 && w.runners[f.id] == nil
	})
	return f, w, store, &calls, children, req, accepted
}

func TestWorkspaceStartRetryResumesExactDurableChain(t *testing.T) {
	for _, afterTurns := range []int{1, 2} {
		t.Run(strconv.Itoa(afterTurns), func(t *testing.T) {
			f, w, store, calls, children, req, accepted := workspacePausedContinuation(t, afterTurns)
			ctx := context.Background()
			// Repeated read failures retain the receipt and checkpoint, without effects.
			for range 2 {
				previous := store.failures.Load()
				duplicate, err := w.Start(ctx, f.id, "resume-start", req)
				if err != nil || *duplicate.Receipt != *accepted.Receipt {
					t.Fatal("retry lost accepted receipt", duplicate, err)
				}
				workspaceAwait(t, f, func(v *contract.View) bool {
					w.runnerMu.Lock()
					defer w.runnerMu.Unlock()
					return store.failures.Load() > previous && w.runners[f.id] == nil
				})
				if calls.Load() != int32(afterTurns*2) {
					t.Fatal("metadata retry repeated inference", calls.Load())
				}
			}
			// A replacement Workspace must recover from JSON-owned state alone.
			w = &Workspace{service: f.service, planner: w.planner, reports: w.reports, runners: map[string]*workspaceRun{}}
			store.fail.Store(false)
			var retries sync.WaitGroup
			for range 8 {
				retries.Go(func() {
					duplicate, err := w.Start(ctx, f.id, "resume-start", req)
					if err != nil || !duplicate.Accepted || *duplicate.Receipt != *accepted.Receipt {
						t.Error("concurrent retry lost accepted receipt", err)
					}
				})
			}
			retries.Wait()
			view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			if view.Document.Task.State != contract.Partial || view.Document.Task.ReportRef == "" || calls.Load() != 5 || children.Load() != 3 || len(view.Document.Delegations) != 2 || len(view.Document.PlannerTurns) != 3 {
				t.Fatal("continuation repeated effects or lost pending work", view.Document.Task, calls.Load(), children.Load(), len(view.Document.PlannerTurns))
			}
		})
	}
}

func TestWorkspaceContinuationStaysPrivate(t *testing.T) {
	f, w, _, _, _, _, _ := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	view, err := f.service.Get(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	var next string
	for _, turn := range view.Document.PlannerTurns {
		next = turn.WorkspaceNext
	}
	if next == "" {
		t.Fatal("completion did not persist continuation")
	}
	public, err := w.Observe(ctx, f.id, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(public)
	if err != nil {
		t.Fatal(err)
	}
	initial, initialErr := plannerInitialContext(view)
	boundary, boundaryErr := plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, nil)
	tool, toolErr := w.planner.taskContext(ctx, f.id, 0, 8)
	if initialErr != nil || boundaryErr != nil || toolErr != nil {
		t.Fatal(initialErr, boundaryErr, toolErr)
	}
	for _, projected := range []string{string(raw), initial, boundary, tool} {
		if strings.Contains(projected, next) || strings.Contains(projected, "workspace_next") {
			t.Fatal("host continuation escaped a public/model projection")
		}
	}
	// Legacy turns without the optional checkpoint keep their original JSON shape.
	for id, turn := range view.Document.PlannerTurns {
		turn.WorkspaceNext = ""
		view.Document.PlannerTurns[id] = turn
	}
	raw, err = json.Marshal(view.Document)
	if err != nil || strings.Contains(string(raw), "workspace_next") {
		t.Fatal("empty checkpoint changed legacy JSON", err)
	}
}

func TestWorkspaceResumeChainAtTurnLimit(t *testing.T) {
	f := foundation(t, true, 1)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	doc := &view.Document
	doc.PlannerTurns = map[string]contract.PlannerTurn{}
	root := workspacePlannerKey(f.id, "start/retained-command")
	key := root
	for i := range contract.MaxPlannerTurns {
		next := workspacePlannerKey(f.id, "successor/"+strconv.Itoa(i))
		turn := contract.PlannerTurn{ID: strconv.Itoa(i), KeyHash: plannerHash(PlannerRequest{TaskID: f.id, Key: key}), Status: "completed", WorkspaceNext: next}
		doc.PlannerTurns[turn.ID] = turn
		key = next
	}
	if got, pending := workspaceResumeKey(doc, root, doc.LastSeq); !pending || got != key {
		t.Fatal("turn limit stranded the accepted successor", got, pending)
	}
	// Unrelated completed interactions cannot choose another command's successor.
	doc.PlannerTurns["unrelated"] = contract.PlannerTurn{ID: "unrelated", KeyHash: "other-command", Status: "completed", WorkspaceNext: "unrelated-next"}
	if got, pending := workspaceResumeKey(doc, root, doc.LastSeq); !pending || got != key {
		t.Fatal("unrelated interaction changed the continuation", got, pending)
	}
}

func TestWorkspaceOldContinuationCannotBypassUserAuthority(t *testing.T) {
	for _, change := range []string{"message", "applied message", "question", "stop"} {
		t.Run(change, func(t *testing.T) {
			f, w, store, calls, children, req, _ := workspacePausedContinuation(t, 1)
			ctx := context.Background()
			if change == "question" {
				if _, err := f.service.AskQuestion(ctx, MessageRequest{Command: f.cmd("question"), Text: "Which operation is allowed?"}); err != nil {
					t.Fatal(err)
				}
			} else if change != "stop" {
				message, err := f.service.AddMessage(ctx, MessageRequest{Command: f.cmd("guidance"), Text: "Use the revised task guidance"})
				if err != nil {
					t.Fatal(err)
				}
				if change == "applied message" {
					if _, err := f.service.ApplyMessage(ctx, ApplyMessageRequest{Command: f.cmd("apply"), MessageID: message.EntityID}); err != nil {
						t.Fatal(err)
					}
				}
			}
			store.fail.Store(false)
			if change == "stop" {
				if _, err := w.Stop(ctx, f.id, "stop"); err != nil {
					t.Fatal(err)
				}
				workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			}
			if duplicate, err := w.Start(ctx, f.id, "resume-start", req); err != nil || !duplicate.Accepted {
				t.Fatal("old receipt became unavailable", err)
			}
			workspaceAwait(t, f, func(v *contract.View) bool {
				w.runnerMu.Lock()
				defer w.runnerMu.Unlock()
				return w.runners[f.id] == nil
			})
			if calls.Load() != 2 || children.Load() != 2 {
				t.Fatal("old continuation bypassed new guidance, questions or Stop", calls.Load(), children.Load())
			}
		})
	}
}
