package autopilot

import (
	"context"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// Pending facts belong to this process only. Recovery in another process cannot
// infer them from the absence of a terminal acknowledgement.
type pendingAttemptSettlement struct {
	claim  string
	state  contract.AttemptState
	result contract.AttemptResult
}

// retainAttemptSettlement keeps bounded, owned facts for metadata-only retries.
// A second producer cannot replace an already retained result for the identity.
func (s *TaskService) retainAttemptSettlement(req ExecuteAttemptRequest, state contract.AttemptState, result contract.AttemptResult) bool {
	if !validID(req.TaskID) || !validID(req.AttemptID) || !validID(req.ClaimID) || !state.Terminal() || !contract.ValidAttemptResult(state, result.Runs, result) {
		return false
	}
	facts := pendingAttemptSettlement{claim: req.ClaimID, state: state, result: copyExecutedAttemptResult(result)}
	if len(facts.result.Samples) == 0 {
		facts.result.Samples = nil // omitted on the durable JSON boundary
	}
	key := req.TaskID + "/" + req.AttemptID
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, exists := s.attemptSettlements[key]; exists {
		return reflect.DeepEqual(old, facts)
	}
	if len(s.attemptSettlements) >= 128 {
		return false
	}
	if s.attemptSettlements == nil {
		s.attemptSettlements = map[string]pendingAttemptSettlement{}
	}
	s.attemptSettlements[key] = facts
	return true
}

// ReconcileReproductionAttempt settles retained metadata after local work has
// exited. It never starts a consumer, returns a traffic guard or changes usage.
func (s *TaskService) ReconcileReproductionAttempt(ctx context.Context, req ExecuteAttemptRequest) (*contract.ReproductionAttempt, error) {
	if !validID(req.TaskID) || !validID(req.AttemptID) || req.ClaimID != "" && !validID(req.ClaimID) {
		return nil, public(contract.ErrInvalid)
	}
	_, finish, err := s.beginObservation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	lease := &controlLease{service: s}
	lease.active.Store(true)
	defer lease.active.Store(false)
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cleanup = context.WithValue(cleanup, controlLeaseKey{}, lease)
	if _, _, err = s.reconciliationRecord(cleanup, req); err != nil {
		return nil, err
	}
	key := req.TaskID + "/" + req.AttemptID
	s.mu.Lock()
	if run := s.attemptRuns[key]; run != nil && run.active {
		// Only the counted worker may reconcile its own metadata after all
		// preparation/evaluator I/O has exited and its facts were published.
		if !run.settling || ctx.Value(attemptLifecycleKey{}) != run || !s.admittedControl(ctx) {
			s.mu.Unlock()
			return nil, public(contract.ErrConflict)
		}
	}
	binding := s.attemptTraffic[key]
	if binding != nil && binding.active {
		s.mu.Unlock()
		return nil, public(contract.ErrConflict)
	}
	if binding == nil {
		if len(s.attemptTraffic) >= 4096 {
			s.mu.Unlock()
			return nil, public(contract.ErrLimit)
		}
		if s.attemptTraffic == nil {
			s.attemptTraffic = map[string]*attemptTrafficBinding{}
		}
		binding = &attemptTrafficBinding{}
		s.attemptTraffic[key] = binding
	}
	// Registration and this fence use the same mutex. A stale pre-fence read
	// cannot register a new binding while the ledger is being reconciled.
	binding.active, binding.cancel = true, func() {}
	pending, retained := s.attemptSettlements[key]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		binding.active = false
		if binding.terminal {
			delete(s.attemptTraffic, key)
		}
		s.mu.Unlock()
	}()
	if retained && pending.claim != req.ClaimID {
		return nil, public(contract.ErrConflict)
	}
	record, view, err := s.reconciliationRecord(cleanup, req)
	if err != nil {
		return nil, err
	}
	if record.State.Terminal() {
		return s.observeReconciledAttempt(cleanup, req, record, pending, retained)
	}
	if record.State == contract.AttemptReserved {
		return s.reconcileReservedAttempt(cleanup, req)
	}
	if record.State != contract.AttemptRunning && record.State != contract.AttemptUnknown {
		return nil, public(contract.ErrConflict)
	}
	if !retained {
		cause := contract.ErrInterrupted
		if record.CancelRequested || view.StopRequested {
			cause = contract.ErrStopped
		}
		pending.state, pending.result = failedAttemptExecution(record.Runs, cause)
		pending.claim = req.ClaimID
	}
	if !contract.ValidAttemptResult(pending.state, record.Runs, pending.result) {
		return nil, public(contract.ErrConflict)
	}
	completed, err := s.settleExecutedAttempt(cleanup, req, pending.state, pending.result)
	if err == nil {
		return s.observeReconciledAttempt(cleanup, req, completed, pending, true)
	}
	// A write may have committed despite its error. Read facts before returning
	// uncertainty, and never replace a different durable terminal observation.
	if observed, _, readErr := s.reconciliationRecord(cleanup, req); readErr == nil && observed.State.Terminal() {
		return s.observeReconciledAttempt(cleanup, req, observed, pending, retained)
	}
	s.retainAttemptSettlement(req, pending.state, pending.result)
	s.markTrafficUncertain(req.TaskID)
	return nil, public(contract.ErrInterrupted)
}

func (s *TaskService) reconciliationRecord(ctx context.Context, req ExecuteAttemptRequest) (*contract.ReproductionAttempt, *contract.View, error) {
	record, err := s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
	if err != nil {
		return nil, nil, err
	}
	view, err := s.Get(ctx, req.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if record == nil || record.ID != req.AttemptID || record.Owner.TaskID != req.TaskID || record.Epoch != s.epoch || view.Document.Task.Epoch != s.epoch || record.ClaimID != req.ClaimID {
		return nil, nil, public(contract.ErrOwnership)
	}
	if record.State != contract.AttemptReserved && record.ClaimID == "" {
		// Cancelled reserved history has no claim and is still observable.
		if !record.State.Terminal() {
			return nil, nil, public(contract.ErrOwnership)
		}
	}
	return record, view, nil
}

func (s *TaskService) observeReconciledAttempt(ctx context.Context, req ExecuteAttemptRequest, record *contract.ReproductionAttempt, pending pendingAttemptSettlement, retained bool) (*contract.ReproductionAttempt, error) {
	if retained && (record.State != pending.state || !attemptSettlementFactsEqual(record.Result, pending.result)) {
		return nil, public(contract.ErrConflict)
	}
	s.mu.Lock()
	key := req.TaskID + "/" + req.AttemptID
	if old, exists := s.attemptSettlements[key]; exists && old.claim == req.ClaimID && old.state == record.State && attemptSettlementFactsEqual(old.result, record.Result) {
		delete(s.attemptSettlements, key)
	}
	s.mu.Unlock()
	s.syncAttemptTraffic(ctx, req.TaskID, req.AttemptID, record)
	return record, nil
}

func attemptSettlementFactsEqual(a, b contract.AttemptResult) bool {
	// Both forms have identical JSON and receipt semantics because samples is
	// optional. Do not mistake a round trip of an empty list for new facts.
	if len(a.Samples) == 0 {
		a.Samples = nil
	}
	if len(b.Samples) == 0 {
		b.Samples = nil
	}
	return reflect.DeepEqual(a, b)
}

func (s *TaskService) reconcileReservedAttempt(ctx context.Context, req ExecuteAttemptRequest) (*contract.ReproductionAttempt, error) {
	for retry := 0; retry < 5 && ctx.Err() == nil; retry++ {
		record, view, err := s.reconciliationRecord(ctx, req)
		if err != nil {
			break
		}
		if record.State.Terminal() {
			s.syncAttemptTraffic(ctx, req.TaskID, req.AttemptID, record)
			return record, nil
		}
		if record.State != contract.AttemptReserved {
			return nil, public(contract.ErrConflict)
		}
		cancelled, err := s.CancelReproductionAttempt(ctx, AttemptRequest{
			Command: Command{TaskID: req.TaskID, Key: "reconcile-reserved/" + req.AttemptID, ExpectedRevision: view.Document.Task.Revision}, AttemptID: req.AttemptID,
		})
		if err == nil {
			return cancelled, nil
		}
		if errors.Is(err, contract.ErrOwnership) || errors.Is(err, contract.ErrPermission) || errors.Is(err, contract.ErrInvalid) || errors.Is(err, contract.ErrNotFound) {
			break
		}
	}
	s.markTrafficUncertain(req.TaskID)
	return nil, public(contract.ErrInterrupted)
}
