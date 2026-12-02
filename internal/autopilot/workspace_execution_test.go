package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func workspaceRecoveryRequest(t *testing.T, w *Workspace, id string) contract.AutopilotResumeRequest {
	t.Helper()
	snapshot, err := w.Get(context.Background(), id)
	if err != nil || snapshot.Execution == nil || snapshot.Execution.State != contract.WorkspaceExecutionPaused || snapshot.Execution.Recovery == nil {
		t.Fatal("paused accepted work has no explicit recovery", snapshot, err)
	}
	return contract.AutopilotResumeRequest{StartRef: snapshot.Execution.Recovery.StartRef, InstanceID: snapshot.Execution.InstanceID,
		ExecutionRevision: snapshot.Execution.Revision, ExpectedRevision: snapshot.Task.Revision}
}

func TestWorkspaceResumeRecoversAfterReloadWithoutExposingPrivateIdentity(t *testing.T) {
	f, old, store, calls, children, _, accepted := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	// A replacement adapter has no diagnostic cache or raw request body.
	w := &Workspace{service: f.service, planner: old.planner, reports: old.reports}
	req := workspaceRecoveryRequest(t, w, f.id)
	view, _ := f.service.Get(ctx, f.id)
	checkpoint, receipt, err := workspaceCheckpoint(&view.Document)
	if err != nil || receipt.Kind != "task_started" {
		t.Fatal("Start did not atomically retain its typed proof", err)
	}
	beforeFailures := store.failures.Load()
	for range 3 {
		observation, err := w.Observe(ctx, f.id, 0)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(observation)
		for _, secret := range []string{"workspace_checkpoint", "resume-start", checkpoint.StartPlannerKey, checkpoint.WakeupPlannerKey, checkpoint.StartKeyHash} {
			if strings.Contains(string(data), secret) {
				t.Fatal("private continuation identity escaped the public snapshot", secret)
			}
		}
	}
	if store.failures.Load() != beforeFailures || calls.Load() != 2 {
		t.Fatal("read or reload dispatched work")
	}
	store.fail.Store(false)
	var deliveries sync.WaitGroup
	for range 8 {
		deliveries.Go(func() {
			result, err := w.Resume(ctx, f.id, req)
			if err != nil || result.Receipt == nil || *result.Receipt != *accepted.Receipt {
				t.Error("concurrent recovery lost original acceptance", result, err)
			}
		})
	}
	deliveries.Wait()
	final := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if final.Document.Task.State != contract.Partial || calls.Load() != 5 || children.Load() != 3 || len(final.Document.PlannerTurns) != 3 || len(final.Document.Delegations) != 2 {
		t.Fatal("recovery repeated effects or lost the durable continuation", final.Document.Task.State, calls.Load(), children.Load())
	}
	if snapshot, err := w.Get(ctx, f.id); err != nil || snapshot.Execution != nil {
		t.Fatal("terminal task retained its execution diagnostic", err)
	}
	if result, err := w.Resume(ctx, f.id, req); err != nil || *result.Receipt != *accepted.Receipt || calls.Load() != 5 {
		t.Fatal("lost final response repeated accepted recovery", result, err)
	}
}

func TestWorkspaceResumeGenerationRequiresAnotherExplicitRecoveryAfterFailure(t *testing.T) {
	f, w, store, calls, _, _, accepted := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	req := workspaceRecoveryRequest(t, w, f.id)
	previous := store.failures.Load()
	if result, err := w.Resume(ctx, f.id, req); err != nil || *result.Receipt != *accepted.Receipt {
		t.Fatal(result, err)
	}
	workspaceAwait(t, f, func(*contract.View) bool {
		w.runnerMu.Lock()
		defer w.runnerMu.Unlock()
		return store.failures.Load() > previous && w.runners[f.id] == nil
	})
	next := workspaceRecoveryRequest(t, w, f.id)
	if next.ExecutionRevision <= req.ExecutionRevision {
		t.Fatal("a second failure did not publish a new generation")
	}
	previous = store.failures.Load()
	for range 4 {
		if result, err := w.Resume(ctx, f.id, req); err != nil || *result.Receipt != *accepted.Receipt {
			t.Fatal("lost response no longer observes its original recovery", result, err)
		}
	}
	w.runnerMu.Lock()
	active := len(w.runners)
	w.runnerMu.Unlock()
	if active != 0 || store.failures.Load() != previous || calls.Load() != 2 {
		t.Fatal("repeating an accepted recovery silently retried orchestration")
	}
	store.fail.Store(false)
	if _, err := w.Resume(ctx, f.id, next); err != nil {
		t.Fatal(err)
	}
	workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if _, err := w.Resume(ctx, f.id, req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("a superseded generation was dispatched or treated as current", err)
	}
}

func TestWorkspaceResumeRepairsReportWithoutRepeatingAnalysis(t *testing.T) {
	f, w, store, calls, children, _, accepted := workspaceNoProgressReportFailure(t)
	ctx := context.Background()
	req := workspaceRecoveryRequest(t, w, f.id)
	snapshot, _ := w.Get(ctx, f.id)
	if snapshot.Execution.Phase != contract.WorkspacePhaseReport || snapshot.Execution.Failure.Code != "CAPACITY_LIMIT" {
		t.Fatal("report failure was not safely categorized", snapshot.Execution)
	}
	before, _ := f.service.Get(ctx, f.id)
	store.fail.Store(false)
	if result, err := w.Resume(ctx, f.id, req); err != nil || *result.Receipt != *accepted.Receipt {
		t.Fatal(result, err)
	}
	final := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if final.Document.Task.ReportRef == "" || calls.Load() != 1 || children.Load() != 0 || store.writes.Load() != 2 || before.Document.Task.Usage != final.Document.Task.Usage {
		t.Fatal("metadata recovery repeated analysis or failed to publish")
	}
}

func TestWorkspaceResumeRejectsStaleReferencesAndUnprovenLegacyDocuments(t *testing.T) {
	f, w, store, calls, _, _, _ := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	req := workspaceRecoveryRequest(t, w, f.id)
	for _, change := range []func(*contract.AutopilotResumeRequest){
		func(r *contract.AutopilotResumeRequest) { r.StartRef = uuid.NewString() },
		func(r *contract.AutopilotResumeRequest) { r.InstanceID = uuid.NewString() },
		func(r *contract.AutopilotResumeRequest) { r.ExecutionRevision++ },
		func(r *contract.AutopilotResumeRequest) { r.ExpectedRevision++ },
	} {
		invalid := req
		change(&invalid)
		if _, err := w.Resume(ctx, f.id, invalid); !errors.Is(err, contract.ErrConflict) {
			t.Fatal("stale recovery was accepted", invalid, err)
		}
	}
	f.store.mu.Lock()
	v := f.store.docs[f.id]
	v.Document.WorkspaceCheckpoint = nil
	f.store.docs[f.id] = v
	f.store.mu.Unlock()
	legacy := &Workspace{service: f.service, planner: w.planner, reports: w.reports}
	if snapshot, err := legacy.Get(ctx, f.id); err != nil || snapshot.Execution != nil {
		t.Fatal("a legacy document invented recovery proof", snapshot, err)
	}
	if _, err := legacy.Resume(ctx, f.id, req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("legacy recovery guessed an original approval", err)
	}
	if calls.Load() != 2 || store.failures.Load() != 1 {
		t.Fatal("invalid reference dispatched work")
	}
}

func TestWorkspaceRecoveryAvailabilityHasItsOwnVersion(t *testing.T) {
	f, w, _, _, _, _, _ := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	before, _ := w.Get(ctx, f.id)
	stale, _ := f.service.Get(ctx, f.id)
	f.service.markTrafficUncertain(f.id)
	after, err := w.Get(ctx, f.id)
	if err != nil || after.Task.Revision != before.Task.Revision || after.Execution.Recovery != nil || after.Execution.Revision <= before.Execution.Revision {
		t.Fatal("runtime uncertainty retained a stale recovery generation", before.Execution, after, err)
	}
	if projected := w.executionSnapshot(stale); projected.Recovery != nil || projected.Revision != after.Execution.Revision {
		t.Fatal("a repeated task snapshot restored unavailable recovery", projected)
	}
	// A lower durable revision must not overwrite the newest availability.
	stale.Document.Task.Revision--
	if projected := w.executionSnapshot(stale); projected.Recovery != nil || projected.Revision != after.Execution.Revision {
		t.Fatal("an older task snapshot rewound runtime metadata", projected)
	}
	request := contract.AutopilotResumeRequest{StartRef: before.Execution.Recovery.StartRef, InstanceID: after.Execution.InstanceID, ExecutionRevision: after.Execution.Revision, ExpectedRevision: after.Task.Revision}
	if _, err := w.Resume(ctx, f.id, request); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("uncertain target work was repeated", err)
	}
}

func TestWorkspaceExecutionDiagnosticsAreBoundedAndDoNotExposeErrors(t *testing.T) {
	w := &Workspace{}
	for i := range maxWorkspaceFailures + 10 {
		w.rememberFailureLocked(fmt.Sprint(i), workspaceFailure{revision: w.nextExecutionLocked(), failure: workspaceDiagnostic(fmt.Errorf("private filesystem path and secret %d", i))})
	}
	if len(w.failures) != maxWorkspaceFailures {
		t.Fatal("diagnostics grew with retained task history", len(w.failures))
	}
	if _, exists := w.failures["0"]; exists {
		t.Fatal("oldest diagnostic was never evicted")
	}
	for _, failure := range w.failures {
		if strings.Contains(failure.failure.Message, "private") || strings.Contains(failure.failure.Message, "secret") {
			t.Fatal("raw internal error escaped the diagnostic")
		}
	}
}

type workspacePlannerAdmissionBarrier struct {
	*memoryStore
	entered, release chan struct{}
	once             sync.Once
}

func (s *workspacePlannerAdmissionBarrier) Get(ctx context.Context, id string) (*contract.View, error) {
	view, err := s.memoryStore.Get(ctx, id)
	pc, _, _, ok := runtime.Caller(2)
	if err == nil && ok && strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".(*Planner).submit") {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.release:
		}
	}
	return view, err
}

func TestWorkspacePlannerAdmissionFencesSupersededWakeup(t *testing.T) {
	f, w, _, calls, _, _, _ := workspacePausedContinuation(t, 1)
	ctx := context.Background()
	barrier := &workspacePlannerAdmissionBarrier{memoryStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.service.store = barrier
	release := sync.OnceFunc(func() { close(barrier.release) })
	t.Cleanup(release)
	request := workspaceRecoveryRequest(t, w, f.id)
	before, _ := f.service.Get(ctx, f.id)
	sequence := before.Document.WorkspaceCheckpoint.WakeupSeq
	if _, err := w.Resume(ctx, f.id, request); err != nil {
		t.Fatal(err)
	}
	select {
	case <-barrier.entered:
	case <-time.After(time.Second):
		t.Fatal("recovery never reached the stale Planner read")
	}
	command := f.cmd("new-guidance")
	command.workspaceKey = workspaceCommandKey(f.id, "message/"+command.Key)
	message, err := f.service.AddMessage(ctx, MessageRequest{Command: command, Text: "Use only the newly selected operation"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ApplyMessage(ctx, ApplyMessageRequest{Command: f.cmd("applied-guidance"), MessageID: message.EntityID}); err != nil {
		t.Fatal(err)
	}
	latest, _ := f.service.Get(ctx, f.id)
	if latest.Document.WorkspaceCheckpoint.WakeupSeq <= sequence {
		t.Fatal("explicit guidance did not advance the typed checkpoint")
	}
	if _, err := f.service.beginPlannerTurn(ctx, plannerTurnRequest{Command: f.cmd("old-delivery"), ClaimID: uuid.NewString(), workspaceExecution: true, workspaceSequence: sequence}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("stale queued delivery passed the durable admission guard", err)
	}
	release()
	view := workspaceAwait(t, f, func(*contract.View) bool {
		w.runnerMu.Lock()
		defer w.runnerMu.Unlock()
		return w.runners[f.id] == nil
	})
	if calls.Load() != 2 || view.Document.Task.ReportRef != "" || view.Document.ReportPendingFactsSHA256 != "" {
		t.Fatal("superseded orchestration dispatched inference or reporting", calls.Load(), view.Document.Task.ReportRef)
	}
	// Observing the old accepted Start cannot replace newer guidance proof.
	if _, err := f.service.Start(ctx, StartRequest{Command: Command{TaskID: f.id, Key: "resume-start", ExpectedRevision: before.Document.WorkspaceCheckpoint.StartRevision - 1, workspaceKey: before.Document.WorkspaceCheckpoint.StartPlannerKey}, PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	final, _ := f.service.Get(ctx, f.id)
	if *final.Document.WorkspaceCheckpoint != *latest.Document.WorkspaceCheckpoint {
		t.Fatal("an original receipt retry replaced the latest explicit wakeup")
	}
}

type workspaceStartWriteFault struct {
	*memoryStore
	ackLost bool
}

func (s *workspaceStartWriteFault) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if write.Receipt.Kind != "task_started" {
		return s.memoryStore.Save(ctx, write)
	}
	if s.ackLost {
		if _, err := s.memoryStore.Save(ctx, write); err != nil {
			return contract.Receipt{}, err
		}
	}
	return contract.Receipt{}, errors.New("private storage acknowledgement failure")
}

func TestWorkspaceStartCheckpointIsAtomicWithAcceptanceIncludingLostACK(t *testing.T) {
	for _, ackLost := range []bool{false, true} {
		t.Run(fmt.Sprint(ackLost), func(t *testing.T) {
			var calls atomic.Int32
			f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "No useful next work"), nil
			}))
			ctx := context.Background()
			if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			f.service.store = &workspaceStartWriteFault{memoryStore: f.store, ackLost: ackLost}
			w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t)}
			if _, err := w.Start(ctx, f.id, "private-start-key", contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}); err == nil {
				t.Fatal("fault injection unexpectedly acknowledged Start")
			}
			view, _ := f.service.Get(ctx, f.id)
			if calls.Load() != 0 || (view.Document.WorkspaceCheckpoint != nil) != ackLost {
				t.Fatal("failed acceptance created work or detached checkpoint proof")
			}
			if !ackLost {
				if snapshot, err := w.Get(ctx, f.id); err != nil || snapshot.Execution != nil {
					t.Fatal("unaccepted Start became resumable", snapshot, err)
				}
				return
			}
			checkpoint, receipt, err := workspaceCheckpoint(&view.Document)
			if err != nil || checkpoint.StartRef == "" {
				t.Fatal("lost acknowledgement detached accepted Start proof", err)
			}
			req := workspaceRecoveryRequest(t, w, f.id)
			result, err := w.Resume(ctx, f.id, req)
			if err != nil || result.Receipt == nil || *result.Receipt != *workspaceReceipt(receipt).Receipt {
				t.Fatal("recovery did not observe the committed Start", result, err)
			}
			workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			if calls.Load() != 1 {
				t.Fatal("lost Start acknowledgement repeated inference", calls.Load())
			}
		})
	}
}

func TestWorkspaceResumePreservesTaskAndRuntimeGuards(t *testing.T) {
	for _, kind := range []string{"question", "stop", "deadline", "epoch", "closed", "owner", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			f, w, store, calls, _, _, _ := workspacePausedContinuation(t, 1)
			ctx := context.Background()
			req := workspaceRecoveryRequest(t, w, f.id)
			want := contract.ErrConflict
			switch kind {
			case "question":
				_, err := f.service.AskQuestion(ctx, MessageRequest{Command: f.cmd("question"), Text: "Which operation is permitted?"})
				if err != nil {
					t.Fatal(err)
				}
				want = plannersdk.ErrWaitingUser
			case "stop":
				if _, err := f.service.Stop(ctx, Command{TaskID: f.id, Key: "stop"}); err != nil {
					t.Fatal(err)
				}
				want = contract.ErrStopped
			case "deadline", "epoch":
				f.store.mu.Lock()
				view := f.store.docs[f.id]
				view.Document.Task.Revision++
				if kind == "deadline" {
					view.Document.Task.DeadlineAt = time.Now().Add(-time.Minute)
					want = contract.ErrBudget
				} else {
					view.Document.Task.Epoch = uuid.NewString()
					want = contract.ErrStopped
				}
				f.store.docs[f.id] = view
				f.store.mu.Unlock()
			case "closed":
				f.service.BeginShutdown()
				want = contract.ErrClosed
			case "owner":
				f.service.owner = func(context.Context) error { return errors.New("private owner failure") }
				want = contract.ErrOwnership
			case "invalid":
				req.ExecutionRevision = 0
				want = contract.ErrInvalid
			}
			if kind != "invalid" {
				if snapshot, err := w.Get(ctx, f.id); err == nil && snapshot.Execution != nil {
					if snapshot.Execution.Recovery != nil {
						t.Fatal("blocked task still advertises recovery", kind)
					}
					req.ExpectedRevision, req.ExecutionRevision = snapshot.Task.Revision, snapshot.Execution.Revision
				}
			}
			if _, err := w.Resume(ctx, f.id, req); !errors.Is(err, want) {
				t.Fatal("recovery bypassed task authority", kind, want, err)
			}
			w.runnerMu.Lock()
			active := len(w.runners)
			w.runnerMu.Unlock()
			if active != 0 || calls.Load() != 2 || store.failures.Load() != 1 {
				t.Fatal("a guard failure dispatched orchestration", kind)
			}
		})
	}
}
