package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

// A runner owns only orchestration. Planner, RoleFactory and their execution
// hosts retain dispatch, permission, budget and cancellation authority.
type workspaceRun struct {
	pending    string
	pendingSeq int64
	lastSeq    int64
	done       chan struct{}
	phase      contract.WorkspaceExecutionPhase
	revision   int64
	resumeFrom int64
}

func workspacePlannerKey(taskID, key string) string {
	return "workspace/" + uuid.NewSHA1(uuid.MustParse(taskID), []byte(key)).String()
}

// Plan accepts one durable interaction before returning to the transport.
func (w *Workspace) Plan(ctx context.Context, taskID, key string) (contract.AutopilotCommandResult, error) {
	if !validID(taskID) || !validKey(key) {
		return contract.AutopilotCommandResult{}, public(contract.ErrInvalid)
	}
	request := PlannerRequest{TaskID: taskID, Key: workspacePlannerKey(taskID, "plan/"+key), PlanningOnly: true}
	view, err := w.service.Get(ctx, taskID)
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	if !view.Document.Task.StartedAt.IsZero() {
		if _, duplicate := findPlannerTurn(&view.Document, plannerHash(request)); !duplicate {
			return contract.AutopilotCommandResult{}, public(contract.ErrConflict)
		}
	}
	accepted, err := w.planner.Submit(ctx, request)
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	result := contract.AutopilotCommandResult{Accepted: true, Journaled: true, Turn: &contract.AutopilotTurn{ID: accepted.TurnID, Status: accepted.Status, Reply: accepted.Reply, Failure: accepted.Failure}}
	if view, readErr := w.service.Get(ctx, taskID); readErr == nil {
		if turn, exists := view.Document.PlannerTurns[accepted.TurnID]; exists {
			projected := workspaceTurn(turn)
			result.Turn = &projected
		}
		if receipt, exists := view.Document.Receipts[plannerHash(request)]; exists {
			result.Receipt = workspaceReceipt(receipt).Receipt
		}
	}
	// Submit owns this planning interaction. Execution is admitted by Start,
	// which has its own phase and key. An old Plan observer never wakes it.
	return result, nil
}

// kick is called only after an explicit user command, never by a read, stream,
// reconnect or startup recovery. Coalescing preserves late user guidance while
// at most one bounded application worker owns a task.
func (w *Workspace) kick(taskID, key string) error {
	return w.schedule(taskID, key, nil)
}

func (w *Workspace) schedule(taskID, key string, resume *contract.AutopilotResumeRequest) error {
	if !validID(taskID) || resume == nil && (key == "" || len(key) > 256) {
		return public(contract.ErrInvalid)
	}
	work, finish, err := w.service.begin(w.service.root)
	if err != nil {
		return err
	}
	view, err := w.service.Get(work, taskID)
	if err != nil {
		finish()
		return err
	}
	commandKey := key
	key = workspacePlannerKey(taskID, key)
	var resumeErr error
	if resume != nil {
		checkpoint, _, proofErr := workspaceCheckpoint(&view.Document)
		if proofErr != nil || checkpoint.StartRef != resume.StartRef {
			finish()
			return contract.ErrConflict
		}
		key = checkpoint.WakeupPlannerKey
		resumeErr = w.resumeGuard(view)
		w.runnerMu.Lock()
		active, previous := w.runners[taskID], w.failures[taskID]
		acknowledged := resume.InstanceID == w.instanceID && (previous.resumeFrom == resume.ExecutionRevision || active != nil && active.resumeFrom == resume.ExecutionRevision)
		w.runnerMu.Unlock()
		if acknowledged {
			finish()
			return nil
		}
	}
	metadataRepair := view.Document.ReportSeal != nil || view.StopRequested
	reportPending := workspaceAnalysisReportPending(&view.Document)
	originalPlannerKey := key
	sequence := view.Document.LastSeq
	if resume != nil {
		sequence = view.Document.WorkspaceCheckpoint.WakeupSeq
	} else if _, original, found := strings.Cut(commandKey, "/"); found {
		if receipt, exists := view.Document.Receipts[identity(taskID, original, "", nil).KeyHash]; exists {
			sequence = receipt.Seq
		}
	}
	if !metadataRepair && !reportPending {
		var pending bool
		key, pending = workspaceResumeKey(&view.Document, key, sequence)
		if !pending {
			finish()
			if resume != nil {
				return public(contract.ErrConflict)
			}
			return nil
		}
	}
	w.runnerMu.Lock()
	resumeFrom := int64(0)
	if previous, found := w.failures[taskID]; found {
		resumeFrom = previous.resumeFrom
	}
	if resume != nil {
		if resume.InstanceID != w.instanceID {
			w.runnerMu.Unlock()
			finish()
			return public(contract.ErrConflict)
		}
		active := w.runners[taskID]
		// A lost response observes this accepted delivery, even if its worker
		// already paused again. It never schedules another repair implicitly.
		if resumeFrom == resume.ExecutionRevision || active != nil && active.resumeFrom == resume.ExecutionRevision {
			w.runnerMu.Unlock()
			finish()
			return nil
		}
		failure, found := w.failures[taskID]
		if active != nil || !found || failure.revision != resume.ExecutionRevision || view.Document.Task.Revision != resume.ExpectedRevision {
			w.runnerMu.Unlock()
			finish()
			return public(contract.ErrConflict)
		}
		if resumeErr != nil {
			w.runnerMu.Unlock()
			finish()
			return public(resumeErr)
		}
		resumeFrom = resume.ExecutionRevision
	}
	if active := w.runners[taskID]; active != nil {
		// A currently accepted observer has no new user command to deliver.
		// It must not replace a newer pending command with an old turn key.
		_, duplicate := findPlannerTurn(&view.Document, plannerHash(PlannerRequest{TaskID: taskID, Key: key}))
		repairReport := reportPending && active.pending == ""
		repairContinuation := key != originalPlannerKey && active.pending == "" && sequence >= active.lastSeq && sequence >= active.pendingSeq
		newerCommand := !duplicate && sequence > active.lastSeq && sequence >= active.pendingSeq
		if metadataRepair || repairReport || repairContinuation || newerCommand {
			active.pending = key
			active.pendingSeq = max(sequence, active.pendingSeq, active.lastSeq)
		}
		w.runnerMu.Unlock()
		finish()
		return nil
	}
	if len(w.runners) >= 128 {
		w.runnerMu.Unlock()
		finish()
		return public(contract.ErrLimit)
	}
	run := &workspaceRun{pending: key, pendingSeq: sequence, done: make(chan struct{}), phase: contract.WorkspacePhaseOrchestration, revision: w.nextExecutionLocked(), resumeFrom: resumeFrom}
	if w.runners == nil {
		w.runners = make(map[string]*workspaceRun)
	}
	w.runners[taskID] = run
	delete(w.failures, taskID)
	w.runnerMu.Unlock()
	go func() {
		defer finish()
		work = context.WithValue(work, workspaceRunContext{}, run)
		defer func() {
			w.runnerMu.Lock()
			if w.runners[taskID] == run {
				delete(w.runners, taskID)
			}
			close(run.done)
			w.runnerMu.Unlock()
		}()
		for commands := 0; commands < contract.MaxPlannerTurns; commands++ {
			w.runnerMu.Lock()
			next := run.pending
			run.lastSeq = run.pendingSeq
			run.pending = ""
			w.runnerMu.Unlock()
			w.executionPhase(work, taskID, contract.WorkspacePhaseOrchestration)
			runErr := w.runTask(work, taskID, next, run.lastSeq)
			w.runnerMu.Lock()
			pending := run.pending != ""
			if !pending {
				// Remove admission atomically with the last pending check. A new
				// command can now install another worker without losing its wakeup.
				delete(w.runners, taskID)
				if runErr != nil && work.Err() == nil {
					w.rememberFailureLocked(taskID, workspaceFailure{revision: w.nextExecutionLocked(), phase: run.phase, failure: workspaceDiagnostic(runErr), resumeFrom: run.resumeFrom})
				} else if run.resumeFrom > 0 {
					// Retain only bounded acknowledgement metadata, not completed work.
					w.rememberFailureLocked(taskID, workspaceFailure{revision: w.nextExecutionLocked(), phase: run.phase, resumeFrom: run.resumeFrom})
				}
			}
			w.runnerMu.Unlock()
			if !pending || work.Err() != nil {
				return
			}
		}
		w.runnerMu.Lock()
		if run.pending != "" && work.Err() == nil {
			w.rememberFailureLocked(taskID, workspaceFailure{revision: w.nextExecutionLocked(), phase: run.phase, failure: workspaceDiagnostic(contract.ErrLimit), resumeFrom: run.resumeFrom})
		}
		w.runnerMu.Unlock()
	}()
	return nil
}

func (w *Workspace) runTask(ctx context.Context, taskID, key string, acceptedSeq ...int64) error {
	phaseKnown, startedPhase := false, false
	sequence := int64(0)
	if len(acceptedSeq) > 0 {
		sequence = acceptedSeq[0]
	}
	for turns := 0; turns < contract.MaxPlannerTurns; turns++ {
		view, err := w.service.Get(ctx, taskID)
		if err != nil || view.Document.Task.State.Terminal() {
			return err
		}
		if workspaceWakeupSuperseded(&view.Document, sequence) {
			return contract.ErrConflict
		}
		started := !view.Document.Task.StartedAt.IsZero()
		if started && len(acceptedSeq) > 0 {
			for _, receipt := range view.Document.Receipts {
				if receipt.Kind == "task_started" && acceptedSeq[0] < receipt.Seq {
					return nil
				}
			}
		}
		if !phaseKnown {
			phaseKnown, startedPhase = true, started
		} else if started != startedPhase {
			// Start owns a fresh key/root. A planning wakeup cannot carry an
			// old interaction into that newly approved execution phase.
			return nil
		}
		if view.StopRequested || view.Document.Task.State == contract.Stopping || view.Document.ReportSeal != nil {
			return w.finishTaskReport(ctx, taskID)
		}
		if view.Document.Task.State == contract.WaitingUser || unansweredQuestions(&view.Document) > 0 {
			return nil
		}
		// An independently accepted interaction has its own key and collector.
		// Wait for it using reads, rather than competing with another dispatch.
		if workspacePlannerActive(&view.Document) {
			w.executionPhase(ctx, taskID, contract.WorkspacePhasePlanner)
			if err := w.waitPlanner(ctx, taskID); err != nil {
				return err
			}
			continue
		}
		if workspaceOwnedWorkActive(&view.Document) {
			w.executionPhase(ctx, taskID, contract.WorkspacePhaseOwnedWork)
			if err := w.waitOwnedWork(ctx, taskID); err != nil {
				return err
			}
			continue
		}
		// A completed Planner turn does not imply that report capture succeeded.
		// Repair settled analysis before observing the old interaction receipt.
		if workspaceAnalysisReportPending(&view.Document) {
			next, err := w.finishOrResume(ctx, taskID)
			if next == "" {
				return err
			}
			key = next
			continue
		}
		if len(acceptedSeq) > 0 {
			var pending bool
			key, pending = workspaceResumeKey(&view.Document, key, acceptedSeq[0])
			if !pending {
				return nil
			}
		} else if old, duplicate := findPlannerTurn(&view.Document, plannerHash(PlannerRequest{TaskID: taskID, Key: key})); duplicate && old.Status != "running" {
			return nil
		}
		before := workspaceProgress(view.Document)
		w.executionPhase(ctx, taskID, contract.WorkspacePhasePlanner)
		observation, runErr := w.planner.Run(ctx, PlannerRequest{TaskID: taskID, Key: key, workspaceExecution: started, workspaceSequence: sequence})
		fresh, err := w.service.Get(ctx, taskID)
		if err != nil {
			return err
		}
		if fresh.Document.Task.State.Terminal() {
			return nil
		}
		if fresh.StopRequested || fresh.Document.Task.State == contract.Stopping {
			return w.finishTaskReport(ctx, taskID)
		}
		if fresh.Document.Task.State == contract.WaitingUser || unansweredQuestions(&fresh.Document) > 0 {
			return nil
		}
		// A rejected old Planner admission cannot hand off to reporting.
		if workspaceWakeupSuperseded(&fresh.Document, sequence) {
			return contract.ErrConflict
		}
		if !started {
			// A prepared plan is shown for explicit Start. No target operation
			// or reporting is inferred merely from a finished planning turn.
			if runErr == nil && workspaceUnappliedMessages(&fresh.Document) && before != workspaceProgress(fresh.Document) {
				key = workspacePlannerKey(taskID, "messages/"+observation.TurnID+"/"+workspaceProgress(fresh.Document))
				continue
			}
			return runErr
		}
		if runErr != nil || observation.Status != "completed" || before == workspaceProgress(fresh.Document) || workspaceAnalysisReportPending(&fresh.Document) {
			next, err := w.finishOrResume(ctx, taskID)
			if next == "" {
				return err
			}
			key = next
			continue
		}
		// New inference requires a completed interaction which changed domain
		// facts. Reading status and accounting never qualifies as progress.
		key = fresh.Document.PlannerTurns[observation.TurnID].WorkspaceNext
		if key == "" {
			return nil
		}
	}
	return w.finishTaskReport(ctx, taskID)
}

// Follow only the accepted command's durable continuation chain. New user
// commands retain authority; observation never selects or starts unrelated work.
func workspaceResumeKey(doc *contract.Document, key string, sequence int64) (string, bool) {
	// Include the unstarted successor after a chain at the turn limit; normal
	// admission can then report exhaustion instead of stranding the task.
	for range contract.MaxPlannerTurns + 1 {
		turn, duplicate := findPlannerTurn(doc, plannerHash(PlannerRequest{TaskID: doc.Task.ID, Key: key}))
		if !duplicate || turn.Status == "running" {
			return key, true
		}
		if turn.WorkspaceNext == "" {
			return "", false
		}
		for _, receipt := range doc.Receipts {
			if receipt.Seq > sequence && workspaceWakeupKind(receipt.Kind) {
				return "", false
			}
		}
		key = turn.WorkspaceNext
	}
	return "", false
}

// The general Planner can legitimately discover further analysis while a
// Reporter plan is active. Its changed facts invalidate the old source; the
// bounded outer loop observes the new obligations instead of sealing old data.
func (w *Workspace) finishOrResume(ctx context.Context, taskID string) (string, error) {
	w.executionPhase(ctx, taskID, contract.WorkspacePhaseReport)
	before, err := w.service.Get(ctx, taskID)
	if err != nil {
		return "", err
	}
	err = w.finishTaskReport(ctx, taskID)
	if err == nil || ctx.Err() != nil || errors.Is(err, contract.ErrOwnership) || errors.Is(err, contract.ErrClosed) {
		return "", err
	}
	after, readErr := w.service.Get(ctx, taskID)
	if readErr != nil {
		return "", readErr
	}
	if after.Document.Task.State == contract.Running && !after.StopRequested && unansweredQuestions(&after.Document) == 0 && (reportFactsSHA(before.Document) != reportFactsSHA(after.Document) || workspaceOwnedWorkActive(&after.Document)) {
		return workspacePlannerKey(taskID, "report-facts-changed/"+workspaceProgress(after.Document)), nil
	}
	return "", err
}

func workspaceProgress(doc contract.Document) string {
	applied := []string{}
	for _, message := range doc.Messages {
		if message.Applied {
			applied = append(applied, message.ID)
		}
	}
	raw, _ := json.Marshal(struct {
		Facts       string
		PlanVersion int64
		Applied     []string
	}{reportFactsSHA(doc), doc.Task.PlanVersion, applied})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func workspacePlannerActive(doc *contract.Document) bool {
	for _, turn := range doc.PlannerTurns {
		if turn.Status == "running" {
			return true
		}
	}
	return false
}

func workspaceUnappliedMessages(doc *contract.Document) bool {
	for _, message := range doc.Messages {
		if (message.Kind == "user" || message.Kind == "answer") && !message.Applied {
			return true
		}
	}
	return false
}

func workspaceAnalysisFinished(doc *contract.Document) bool {
	found := false
	for _, step := range doc.Steps {
		if step.Role == "reporter" || obligationSuperseded(doc, step.ID) || stepContinued(doc, step.ID) {
			continue
		}
		found = true
		if step.Status == "pending" || step.Status == "running" {
			return false
		}
	}
	return found
}

// Settled analysis or an exact durable report decision can repair an old interaction.
// Questions and unapplied guidance still require their own accepted interaction.
func workspaceAnalysisReportPending(doc *contract.Document) bool {
	return doc.Task.State == contract.Running && !doc.Task.StartedAt.IsZero() &&
		(workspaceAnalysisFinished(doc) || doc.ReportPendingFactsSHA256 != "" && doc.ReportPendingFactsSHA256 == reportFactsSHA(*doc)) &&
		unansweredQuestions(doc) == 0 && !workspaceUnappliedMessages(doc)
}

func workspaceOwnedWorkActive(doc *contract.Document) bool {
	for _, state := range doc.FuzzerSteps {
		if state.ObservationPending {
			return true
		}
	}
	for _, delegation := range doc.Delegations {
		if delegation.Status == "running" || delegation.CleanupPending && delegation.Execution != nil {
			return true
		}
	}
	for _, action := range doc.Actions {
		if !terminalAction(action.Status) {
			return true
		}
	}
	for _, resource := range doc.Resources {
		if !terminalResource(resource.Status) {
			return true
		}
	}
	return false
}

func (w *Workspace) waitOwnedWork(ctx context.Context, taskID string) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := w.service.Get(ctx, taskID)
		if err != nil {
			return err
		}
		if view.StopRequested || view.Document.Task.State.Terminal() || !workspaceOwnedWorkActive(&view.Document) {
			return nil
		}
		for _, action := range view.Document.Actions {
			if action.Status == "unknown" {
				return contract.ErrInterrupted
			}
		}
		for _, resource := range view.Document.Resources {
			if resource.Status == "unknown" {
				return contract.ErrInterrupted
			}
		}
		if !view.Document.Task.DeadlineAt.IsZero() && !view.Document.Task.DeadlineAt.After(time.Now()) {
			return w.waitReportQuiescent(ctx, taskID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (w *Workspace) waitPlanner(ctx context.Context, taskID string) error {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	cutoff, cleanupCutoff := time.Now().Add(5*time.Minute), time.Time{}
	reconciled := false
	for {
		view, err := w.service.Get(ctx, taskID)
		if err != nil {
			return err
		}
		if !workspacePlannerActive(&view.Document) {
			return nil
		}
		if (view.StopRequested || !view.Document.Task.DeadlineAt.IsZero() && !view.Document.Task.DeadlineAt.After(time.Now())) && cleanupCutoff.IsZero() {
			cleanupCutoff = time.Now().Add(30 * time.Second)
		}
		if time.Now().After(cutoff) || !cleanupCutoff.IsZero() && time.Now().After(cleanupCutoff) {
			return contract.ErrInterrupted
		}
		w.service.mu.Lock()
		owner := w.service.plannerRuns[taskID]
		w.service.mu.Unlock()
		if owner == nil {
			if reconciled {
				return contract.ErrInterrupted
			}
			for _, turn := range view.Document.PlannerTurns {
				if turn.Status == "running" {
					if _, err := w.planner.reconcileTurn(PlannerRequest{TaskID: taskID}, turn); err != nil {
						return err
					}
					reconciled = true
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
