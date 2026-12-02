package autopilot

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type fuzzerRun struct {
	done      chan struct{}
	runID     string
	uncertain bool // guarded by TaskService.mu; retained if durable fencing failed
}

func (h *FuzzerHost) ensureObserver(ctx context.Context, binding RoleBinding) error {
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return err
	}
	if !state.ObservationPending {
		return nil
	}
	if !validID(state.RunID) || !validID(state.StartOperationID) {
		return contract.ErrInvalid
	}
	root, err := h.service.TaskContext(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	worker, finish, err := h.service.begin(root)
	if err != nil {
		return err
	}
	key := binding.TaskID + "/" + binding.StepID
	h.service.mu.Lock()
	if h.service.fuzzerRuns == nil {
		h.service.fuzzerRuns = map[string]*fuzzerRun{}
	}
	if existing := h.service.fuzzerRuns[key]; existing != nil {
		uncertain := existing.uncertain
		h.service.mu.Unlock()
		finish()
		if existing.runID != state.RunID || uncertain {
			return contract.ErrConflict
		}
		return nil
	}
	if len(h.service.fuzzerRuns) >= 128 {
		h.service.mu.Unlock()
		finish()
		return contract.ErrLimit
	}
	run := &fuzzerRun{done: make(chan struct{}), runID: state.RunID}
	h.service.fuzzerRuns[key] = run
	h.service.mu.Unlock()
	go func() {
		defer finish()
		defer func() {
			h.service.mu.Lock()
			close(run.done)
			if !run.uncertain {
				delete(h.service.fuzzerRuns, key)
			}
			h.service.mu.Unlock()
		}()
		lease := &controlLease{service: h.service}
		lease.active.Store(true)
		defer lease.active.Store(false)
		terminal := cloneRoleBinding(binding)
		terminal.Input.Input.CompletionCondition = "run_terminal"
		observeErr := fuzzerObserveSafe(func() error { _, _, err := h.observe(worker, terminal, true); return err })
		if observeErr == nil {
			return
		}
		h.service.mu.Lock()
		run.uncertain = true
		h.service.mu.Unlock()
		h.service.cancelTask(binding.TaskID)
		cleanup, cancel := context.WithTimeout(context.Background(), h.options.CleanupTimeout)
		defer cancel()
		cleanup = context.WithValue(cleanup, controlLeaseKey{}, lease)
		current := state
		if _, fresh, readErr := h.state(cleanup, binding); readErr == nil {
			current = fresh
		}
		if current.RunID != "" {
			if err := fuzzerObserveSafe(func() error {
				_ = h.ports.Stop(cleanup, current.CampaignID, current.RunID)
				_, _, err := h.observe(cleanup, terminal, true)
				return err
			}); err == nil {
				return
			}
		}
		// Unconfirmed cleanup keeps the exact identities and fences subsequent
		// work. No observation failure grants permission to replay an effect.
		settle, cancelSettle := context.WithTimeout(context.Background(), h.options.CleanupTimeout)
		defer cancelSettle()
		settle = context.WithValue(settle, controlLeaseKey{}, lease)
		_, unknownErr := h.service.plannerCommand(settle, binding.TaskID, "fuzzer-unknown:"+binding.StepID, func(command Command) (contract.Receipt, error) {
			return h.service.mutate(settle, command, "fuzzer_observation_updated", struct{ Step string }{binding.StepID}, true, func(doc *contract.Document) (string, error) {
				markStepWorkUnknown(doc, binding.StepID)
				refreshCleanup(doc)
				return binding.StepID, nil
			})
		})
		h.service.mu.Lock()
		run.uncertain = unknownErr != nil
		h.service.mu.Unlock()
	}()
	return nil
}

func fuzzerObserveSafe(run func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = contract.ErrRoleUnavailable
		}
	}()
	return run()
}

// observe considers preparation and the exact run together. A terminal failed
// operation with no run is a known failure, never an infinite polling loop.
func (h *FuzzerHost) observe(ctx context.Context, binding RoleBinding, wait bool) (FuzzerOperation, FuzzerRun, error) {
	ticker := time.NewTicker(h.options.PollInterval)
	defer ticker.Stop()
	for {
		_, state, err := h.state(ctx, binding)
		if err != nil {
			return FuzzerOperation{}, FuzzerRun{}, err
		}
		if state.StartOperationID == "" || state.RunID == "" {
			return FuzzerOperation{}, FuzzerRun{}, contract.ErrNotFound
		}
		op, err := h.ports.Operation(ctx, state.StartOperationID)
		if err != nil {
			return op, FuzzerRun{}, err
		}
		if op.ID != state.StartOperationID || op.RunID != state.RunID || op.CampaignID != state.CampaignID {
			return op, FuzzerRun{}, contract.ErrConflict
		}
		run, readErr := h.ports.Run(ctx, state.CampaignID, state.RunID)
		if readErr != nil && !errors.Is(readErr, contract.ErrNotFound) {
			return op, run, readErr
		}
		if readErr == nil && (run.ID != state.RunID || run.CampaignID != state.CampaignID || run.TestsDone < 0 || run.FindingsN < 0) {
			return op, run, contract.ErrConflict
		}
		if readErr == nil && run.Started && !state.ObservedStarted {
			err = h.update(ctx, binding, "fuzzer-observed-start:"+binding.StepID, struct{ Run string }{state.RunID}, func(s *contract.FuzzerStep) error { s.ObservedStarted = true; return nil })
			if err != nil {
				return op, run, err
			}
		}
		terminal := readErr == nil && fuzzerRunTerminal(run.Status)
		preparationFailed := fuzzerOperationTerminal(op.Status) && op.Status != "COMPLETED"
		if fuzzerOperationTerminal(op.Status) && (terminal || preparationFailed && errors.Is(readErr, contract.ErrNotFound)) {
			if err = h.settleRun(ctx, binding, state, op, run); err != nil {
				return op, run, err
			}
			if preparationFailed && !terminal {
				return op, run, contract.ErrRoleUnavailable
			}
			return op, run, nil
		}
		if !wait || binding.Input.Input.CompletionCondition == "run_started" && readErr == nil && run.Started && op.Status == "COMPLETED" {
			return op, run, nil
		}
		if fuzzerOperationTerminal(op.Status) && op.Status == "COMPLETED" && errors.Is(readErr, contract.ErrNotFound) {
			return op, run, contract.ErrConflict
		}
		select {
		case <-ctx.Done():
			return op, run, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (h *FuzzerHost) settleRun(ctx context.Context, binding RoleBinding, state contract.FuzzerStep, op FuzzerOperation, run FuzzerRun) error {
	if err := h.settleOperationLinks(ctx, binding, "campaign_start", op.Status); err != nil {
		return err
	}
	err := h.update(ctx, binding, "fuzzer-observed-terminal:"+binding.StepID, struct {
		Run    string
		Status string
	}{state.RunID, run.Status}, func(s *contract.FuzzerStep) error {
		s.ObservationPending = false
		s.ObservedStarted = s.ObservedStarted || run.Started
		s.RunStatus = run.Status
		if s.RunStatus == "" {
			s.RunStatus = "FAILED"
		}
		return nil
	})
	if err == nil {
		h.service.mu.Lock()
		key := binding.TaskID + "/" + binding.StepID
		if observer := h.service.fuzzerRuns[key]; observer != nil && observer.uncertain {
			delete(h.service.fuzzerRuns, key)
		}
		h.service.mu.Unlock()
	}
	return err
}

func (s *TaskService) fuzzerStartedReady(doc *contract.Document, stepID string, result *contract.RoleResult) bool {
	if result == nil || result.Outcome != "ready" || doc.Steps[stepID].Role != "fuzzer" {
		return false
	}
	decoded, err := roles.DecodeData("fuzzer", result.Data)
	if err != nil {
		return false
	}
	data := decoded.(*roles.FuzzerData)
	if data.CompletionCondition != "run_started" || !data.PendingObservation || len(data.RunRefs) != 1 || len(data.CampaignRefs) != 1 {
		return false
	}
	state := doc.FuzzerSteps[stepID]
	if !state.ObservedStarted || data.RunRefs[0] != state.RunID || data.CampaignRefs[0] != state.CampaignID {
		return false
	}
	if !state.ObservationPending {
		return state.RunStatus == "FINISHED" && !stepHasWork(doc, stepID)
	}
	startActionID := ""
	for _, resource := range doc.Resources {
		if resource.Kind == "run" && resource.RunID == state.RunID && resource.ResourceID == state.CampaignID && doc.Actions[resource.ActionID].StepID == stepID {
			if startActionID != "" && startActionID != resource.ActionID {
				return false
			}
			startActionID = resource.ActionID
		}
	}
	if startActionID == "" {
		return false
	}
	for _, action := range doc.Actions {
		if action.StepID == stepID && action.Status == "unknown" {
			return false
		}
		if action.StepID == stepID && !terminalAction(action.Status) && (action.Kind != "campaign_start" || action.ID != startActionID) {
			return false
		}
	}
	for _, resource := range doc.Resources {
		if doc.Actions[resource.ActionID].StepID != stepID || terminalResource(resource.Status) {
			continue
		}
		if resource.Status == "unknown" {
			return false
		}
		if resource.ActionID == startActionID && resource.Kind == "run" && resource.RunID == state.RunID && resource.ResourceID == state.CampaignID {
			continue
		}
		if resource.ActionID == startActionID && resource.Kind == "operation" && resource.ResourceID == state.StartOperationID {
			continue
		}
		return false
	}
	s.mu.Lock()
	run := s.fuzzerRuns[doc.Task.ID+"/"+stepID]
	live := run != nil && !run.uncertain && run.runID == state.RunID
	s.mu.Unlock()
	return live
}
