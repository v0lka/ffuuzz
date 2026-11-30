package autopilot

import (
	"context"
	"errors"
	"strings"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
)

const maxWorkspaceFailures = 128

type workspaceFailure struct {
	revision      int64
	phase         contract.WorkspaceExecutionPhase
	failure       contract.AutopilotExecutionFailure
	resumeFrom    int64
	taskRevision  int64
	recoveryKnown bool
	recoverable   bool
}

type workspaceRunContext struct{}

// Invalid transport arguments must reach normal validation without a UUID panic.
func workspaceCommandKey(taskID, key string) string {
	if !validID(taskID) {
		return ""
	}
	return workspacePlannerKey(taskID, key)
}

func workspaceStartRef(taskID, hash string) string {
	return uuid.NewSHA1(uuid.MustParse(taskID), []byte("workspace-start/"+hash)).String()
}

func checkpointWorkspaceCommand(doc *contract.Document, r contract.Receipt, plannerKey string) {
	if r.Kind == "task_started" {
		doc.WorkspaceCheckpoint = &contract.WorkspaceCheckpoint{
			StartRef: workspaceStartRef(r.TaskID, r.KeyHash), StartKeyHash: r.KeyHash,
			StartRevision: r.Revision, StartSeq: r.Seq, StartPlanVersion: doc.Task.PlanVersion,
			StartConstraintsRef: doc.Task.ApprovedConstraintsRef, StartPlannerKey: plannerKey,
		}
	}
	if c := doc.WorkspaceCheckpoint; c != nil {
		c.WakeupKeyHash, c.WakeupPlannerKey, c.WakeupSeq = r.KeyHash, plannerKey, r.Seq
	}
}

// Proof is private and immutable at Start; only a newer explicit user command
// changes the wakeup. Never infer a missing legacy root from unrelated turns.
func workspaceCheckpoint(doc *contract.Document) (*contract.WorkspaceCheckpoint, contract.Receipt, error) {
	c := doc.WorkspaceCheckpoint
	if c == nil || !validID(doc.Task.ID) || !validID(c.StartRef) || c.StartRevision < 2 || c.StartSeq < 1 || c.StartPlanVersion < 1 || !validID(c.StartConstraintsRef) {
		return nil, contract.Receipt{}, contract.ErrConflict
	}
	keyValid := func(key string) bool {
		return strings.HasPrefix(key, "workspace/") && validID(strings.TrimPrefix(key, "workspace/"))
	}
	if !keyValid(c.StartPlannerKey) || !keyValid(c.WakeupPlannerKey) {
		return nil, contract.Receipt{}, contract.ErrConflict
	}
	r, ok := doc.Receipts[c.StartKeyHash]
	want := identity(doc.Task.ID, "", "task_started", struct {
		Version     int64
		Constraints string
	}{c.StartPlanVersion, c.StartConstraintsRef})
	if !ok || r.TaskID != doc.Task.ID || r.EntityID != doc.Task.ID || r.Kind != "task_started" || r.Fingerprint != want.Fingerprint || r.Revision != c.StartRevision || r.Seq != c.StartSeq || c.StartRef != workspaceStartRef(doc.Task.ID, r.KeyHash) {
		return nil, contract.Receipt{}, contract.ErrConflict
	}
	wake, ok := doc.Receipts[c.WakeupKeyHash]
	if !ok || wake.TaskID != doc.Task.ID || !workspaceWakeupKind(wake.Kind) || wake.Seq != c.WakeupSeq || wake.Seq < r.Seq || wake.Seq > doc.LastSeq {
		return nil, contract.Receipt{}, contract.ErrConflict
	}
	if wake.Kind == "task_started" && (wake.KeyHash != r.KeyHash || c.WakeupPlannerKey != c.StartPlannerKey) {
		return nil, contract.Receipt{}, contract.ErrConflict
	}
	for _, receipt := range doc.Receipts {
		if workspaceWakeupKind(receipt.Kind) && receipt.Seq > c.WakeupSeq {
			return nil, contract.Receipt{}, contract.ErrConflict
		}
	}
	return c, r, nil
}

func workspaceWakeupKind(kind string) bool {
	return kind == "task_started" || kind == "message_received" || kind == "question_answered" || kind == "step_continued"
}

func workspaceWakeupSuperseded(doc *contract.Document, sequence int64) bool {
	return sequence > 0 && doc.WorkspaceCheckpoint != nil && doc.WorkspaceCheckpoint.WakeupSeq > sequence
}

func (w *Workspace) resumeGuard(view *contract.View) error {
	doc := &view.Document
	if view.StopRequested || doc.Task.State.Terminal() || doc.Task.State == contract.Stopping || doc.Task.Epoch != w.service.epoch {
		return contract.ErrStopped
	}
	if doc.Task.State == contract.WaitingUser || unansweredQuestions(doc) > 0 {
		return plannersdk.ErrWaitingUser
	}
	if doc.Task.State != contract.Running || doc.Task.StartedAt.IsZero() || pendingRequiredContinuation(doc) {
		return contract.ErrConflict
	}
	if hasUnknownWork(doc) || w.service.fuzzerTaskUncertain(doc.Task.ID) || w.service.trafficTaskUncertain(doc.Task.ID) {
		return contract.ErrInterrupted
	}
	if !doc.Task.DeadlineAt.After(time.Now()) && doc.ReportSeal == nil && !workspaceAnalysisReportPending(doc) {
		return contract.ErrBudget
	}
	w.service.mu.Lock()
	closed := w.service.closed
	w.service.mu.Unlock()
	if closed {
		return contract.ErrClosed
	}
	return nil
}

func workspaceDiagnostic(err error) contract.AutopilotExecutionFailure {
	code, message := "STORAGE_UNAVAILABLE", "Task orchestration could not continue; inspect saved work before resuming"
	switch {
	case err == nil:
		code, message = "ORCHESTRATION_INACTIVE", "The accepted task has no active orchestration worker"
	case errors.Is(err, contract.ErrOwnership):
		code, message = "OWNERSHIP_LOST", "Task orchestration lost runtime ownership"
	case errors.Is(err, contract.ErrInterrupted):
		code, message = "OUTCOME_UNKNOWN", "Task orchestration requires observation of uncertain work"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code, message = "OUTCOME_UNKNOWN", "Task orchestration stopped before its observation completed"
	case errors.Is(err, contract.ErrLimit):
		code, message = "CAPACITY_LIMIT", "Task orchestration reached a retained state or execution limit"
	case errors.Is(err, contract.ErrConflict), errors.Is(err, contract.ErrPermission), errors.Is(err, contract.ErrInvalid), errors.Is(err, contract.ErrBudget), errors.Is(err, contract.ErrStopped), errors.Is(err, contract.ErrNotFound):
		code, message = "INVALID_STATE", "Task orchestration stopped at a state or permission check"
	}
	return contract.AutopilotExecutionFailure{Code: code, Message: message}
}

// These records are runtime diagnostics, not durable task history. Replacing a
// worker clears its old failure; eviction never removes accepted command proof.
func (w *Workspace) rememberFailureLocked(taskID string, failure workspaceFailure) {
	if w.failures == nil {
		w.failures = make(map[string]workspaceFailure)
	}
	if _, exists := w.failures[taskID]; !exists && len(w.failures) >= maxWorkspaceFailures {
		oldest, revision := "", int64(^uint64(0)>>1)
		for id, old := range w.failures {
			if old.revision < revision {
				oldest, revision = id, old.revision
			}
		}
		delete(w.failures, oldest)
	}
	w.failures[taskID] = failure
}

func (w *Workspace) nextExecutionLocked() int64 {
	if w.instanceID == "" {
		w.instanceID = uuid.NewString()
	}
	w.executionSeq++
	return w.executionSeq
}

func (w *Workspace) executionPhase(ctx context.Context, taskID string, phase contract.WorkspaceExecutionPhase) {
	run, _ := ctx.Value(workspaceRunContext{}).(*workspaceRun)
	if run == nil {
		return
	}
	w.runnerMu.Lock()
	defer w.runnerMu.Unlock()
	if w.runners[taskID] == run && run.phase != phase {
		run.phase, run.revision = phase, w.nextExecutionLocked()
	}
}

func (w *Workspace) executionSnapshot(view *contract.View) *contract.AutopilotExecution {
	id := view.Document.Task.ID
	checkpoint, _, proofErr := workspaceCheckpoint(&view.Document)
	guardErr := w.resumeGuard(view)
	w.runnerMu.Lock()
	defer w.runnerMu.Unlock()
	if view.Document.Task.State.Terminal() {
		if previous := w.failures[id]; previous.resumeFrom > 0 {
			previous.failure = contract.AutopilotExecutionFailure{}
			w.failures[id] = previous
		} else {
			delete(w.failures, id)
		}
		return nil
	}
	if run := w.runners[id]; run != nil {
		return &contract.AutopilotExecution{InstanceID: w.instanceID, Revision: run.revision, State: contract.WorkspaceExecutionRunning, Phase: run.phase}
	}
	failure, found := w.failures[id]
	if !found || failure.failure.Code == "" {
		if proofErr != nil || guardErr != nil {
			return nil
		}
		failure = workspaceFailure{revision: w.nextExecutionLocked(), phase: contract.WorkspacePhaseOrchestration, failure: workspaceDiagnostic(nil), resumeFrom: failure.resumeFrom}
		w.rememberFailureLocked(id, failure)
	}
	available := proofErr == nil && guardErr == nil
	// Older task reads cannot restore a withdrawn action. At the same durable
	// revision, runtime uncertainty, shutdown and deadline expiry only close it.
	if failure.recoveryKnown && (view.Document.Task.Revision < failure.taskRevision || view.Document.Task.Revision == failure.taskRevision && !failure.recoverable) {
		available = failure.recoverable
	}
	if !failure.recoveryKnown || failure.recoverable != available {
		failure.revision = w.nextExecutionLocked()
	}
	failure.recoveryKnown, failure.recoverable = true, available
	failure.taskRevision = max(failure.taskRevision, view.Document.Task.Revision)
	w.failures[id] = failure
	out := &contract.AutopilotExecution{InstanceID: w.instanceID, Revision: failure.revision, State: contract.WorkspaceExecutionPaused, Phase: failure.phase, Failure: &failure.failure}
	if available && checkpoint != nil {
		out.Recovery = &contract.AutopilotRecovery{StartRef: checkpoint.StartRef}
	}
	return out
}

// Resume redelivers the latest proven wakeup of the original approval. It is
// not another Start and creates no command receipt, claim or approval.
func (w *Workspace) Resume(ctx context.Context, taskID string, req contract.AutopilotResumeRequest) (contract.AutopilotCommandResult, error) {
	if !validID(taskID) || !validID(req.StartRef) || !validID(req.InstanceID) || req.ExecutionRevision < 1 || req.ExpectedRevision < 1 {
		return contract.AutopilotCommandResult{}, public(contract.ErrInvalid)
	}
	view, err := w.service.Get(ctx, taskID)
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	checkpoint, receipt, err := workspaceCheckpoint(&view.Document)
	if err != nil || checkpoint.StartRef != req.StartRef {
		return contract.AutopilotCommandResult{}, public(contract.ErrConflict)
	}
	if err := w.schedule(taskID, "", &req); err != nil {
		return workspaceReceipt(receipt), public(err)
	}
	return workspaceReceipt(receipt), nil
}
