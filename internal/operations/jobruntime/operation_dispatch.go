package jobruntime

import (
	"context"
	"time"

	"ffuuzz/internal/operations/contract"
)

// Effect executes accepted work once; receipt reconciliation never recreates it.
type Effect func(context.Context) (string, any, error)

// Submission describes scheduling and an optional application guard before execution.
// Arguments are intentionally absent: only fingerprints reach the runtime ledger.
type Submission struct {
	Operation    Operation
	Interruption string
	Control      bool
	Prepare      func(context.Context, Operation) (context.Context, error)
}

// Keep accepted closures until dispatch or final persistence is unambiguous.
// Nothing here reconstructs or retries external effects after a process restart.
type operationSubmission struct {
	spec         Operation
	run          Effect
	interruption string
	control      bool
	prepare      func(context.Context, Operation) (context.Context, error)
	release      func()
	dispatched   bool
	reconciling  bool
}

// Call under submissionsMu after the effect finishes or can no longer run.
func (item *operationSubmission) releaseInputs() {
	if item.release != nil {
		item.release()
		item.release = nil
	}
	item.run = nil
	item.prepare = nil
}

func (s *Coordinator) releaseSubmissionInputs(item *operationSubmission) {
	s.submissionsMu.Lock()
	defer s.submissionsMu.Unlock()
	item.releaseInputs()
}

func (s *Coordinator) registerSubmission(in Submission, run Effect, release func()) (*operationSubmission, bool, error) {
	spec := in.Operation
	s.submissionsMu.Lock()
	defer s.submissionsMu.Unlock()
	if old := s.submissions[spec.KeyHash]; old != nil {
		if old.spec.Fingerprint != spec.Fingerprint || old.spec.Kind != spec.Kind {
			return nil, false, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", contract.KindConflict)
		}
		return old, false, nil
	}
	// Ordinary uncertain claims cannot consume the reserved stop admission capacity.
	capacity := 64
	if in.Control {
		capacity = 16
	}
	if s.submissionCounts[in.Control] >= capacity {
		return nil, false, contract.Fail("BUSY", "operation reconciliation capacity reached", contract.KindBusy)
	}
	item := &operationSubmission{spec: spec, run: run, interruption: in.Interruption, control: in.Control, prepare: in.Prepare, release: release}
	s.submissions[spec.KeyHash] = item
	s.submissionCounts[in.Control]++
	return item, true, nil
}

func (s *Coordinator) forgetSubmission(item *operationSubmission) {
	s.submissionsMu.Lock()
	defer s.submissionsMu.Unlock()
	if s.submissions[item.spec.KeyHash] == item {
		delete(s.submissions, item.spec.KeyHash)
		if !item.reconciling {
			s.submissionCounts[item.control]--
		}
		item.releaseInputs()
	}
}

// A queued receipt discovered after a lost INSERT acknowledgement still gets an executor.
func (s *Coordinator) dispatchSubmission(item *operationSubmission, receipt *Operation) (*Operation, error) {
	s.submissionsMu.Lock()
	if item.dispatched {
		s.submissionsMu.Unlock()
		return receipt, nil
	}
	item.dispatched = true
	// The runner owns a stable copy while the registry can release its references.
	run, prepare := item.run, item.prepare
	s.submissionsMu.Unlock()
	if receipt.Status != "QUEUED" {
		s.forgetSubmission(item)
		return receipt, nil
	}
	o := *receipt
	lane, limit, timeout := operationBudget(item.control)
	err := s.Tasks.StartInterruptible(lane, o.ID, limit, time.Now().Add(timeout), item.interruption, func(ctx context.Context) {
		if s.runOperation(ctx, o, item, run, prepare) {
			s.forgetSubmission(item)
		}
	})
	if err != nil {
		// Only the terminal receipt remains when the effect was never scheduled.
		s.releaseSubmissionInputs(item)
		o.Status, o.ErrorCode = "FAILED", "BUSY"
		if err == ErrClosed {
			o.Status, o.ErrorCode = "INTERRUPTED", "SHUTDOWN"
		}
		if persistErr := s.persistOperation(&o); persistErr != nil {
			s.reconcileTerminal(o, item)
			return nil, persistErr
		}
		s.forgetSubmission(item)
		return &o, nil
	}
	return receipt, nil
}

// Reconcile receipt acceptance, never external effects, while the owning runtime is alive.
func (s *Coordinator) reconcileClaim(item *operationSubmission) {
	s.submissionsMu.Lock()
	if item.reconciling || item.dispatched || s.submissions[item.spec.KeyHash] != item {
		s.submissionsMu.Unlock()
		return
	}
	item.reconciling = true
	s.submissionsMu.Unlock()
	// The submission already reserved a slot. A second admission cap could strand it.
	err := s.Tasks.Start("acceptance_reconcile", item.spec.ID, 0, time.Time{}, func(ctx context.Context) {
		defer s.finishClaimReconciliation(item)
		defer func() {
			// Every shutdown exit settles the receipt, including the wait between attempts.
			if s.Tasks.Context().Err() != nil {
				if err := s.settleClaimOnShutdown(item); err != nil && s.cfg.OnBackgroundError != nil {
					s.cfg.OnBackgroundError(err)
				}
			}
		}()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
			done, err := s.reconcileClaimAttempt(lookup, item)
			cancel()
			if done {
				if err != nil && s.cfg.OnBackgroundError != nil {
					s.cfg.OnBackgroundError(err)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	if err != nil {
		// Submit still owns the key when shutdown rejects the background worker.
		if err == ErrClosed {
			err = s.settleClaimLocked(item)
		}
		s.finishClaimReconciliation(item)
		if err != nil && s.cfg.OnBackgroundError != nil {
			s.cfg.OnBackgroundError(err)
		}
	}
}

func (s *Coordinator) finishClaimReconciliation(item *operationSubmission) {
	s.submissionsMu.Lock()
	defer s.submissionsMu.Unlock()
	item.reconciling = false
	if s.submissions[item.spec.KeyHash] != item {
		// A forgotten claim occupies its slot until its worker has finished reporting.
		s.submissionCounts[item.control]--
	} else if !item.dispatched {
		// Keep unresolved receipts visible to Close without retaining their input leases.
		item.releaseInputs()
	}
}

// Readback shares the shutdown budget and cannot create a new receipt.
func (s *Coordinator) lookupSubmission(key string) (*Operation, error) {
	ctx, cancel := context.WithTimeout(s.Tasks.CompletionContext(), 5*time.Second)
	defer cancel()
	return s.cfg.Ledger.Lookup(ctx, key)
}

func (s *Coordinator) pendingSubmission(item *operationSubmission) bool {
	s.submissionsMu.Lock()
	defer s.submissionsMu.Unlock()
	return s.submissions[item.spec.KeyHash] == item && !item.dispatched
}

func (s *Coordinator) settleClaimOnShutdown(item *operationSubmission) error {
	unlock, err := s.Tasks.lock(s.Tasks.CompletionContext(), "operation_acceptance:"+item.spec.KeyHash)
	if err != nil {
		return err
	}
	defer unlock()
	return s.settleClaimLocked(item)
}

func (s *Coordinator) settleClaimLocked(item *operationSubmission) error {
	if !s.pendingSubmission(item) {
		return nil
	}
	receipt, err := s.lookupSubmission(item.spec.KeyHash)
	if err != nil || !item.matches(receipt) {
		return err
	}
	_, err = s.dispatchSubmission(item, receipt)
	return err
}

func (item *operationSubmission) matches(receipt *Operation) bool {
	return receipt != nil && receipt.Kind == item.spec.Kind && receipt.Fingerprint == item.spec.Fingerprint
}

// Hold the same key as an explicit retry until this claim and its dispatch settle.
func (s *Coordinator) reconcileClaimAttempt(ctx context.Context, item *operationSubmission) (bool, error) {
	ctx, unlock, err := s.Tasks.Lock(ctx, "operation_acceptance:"+item.spec.KeyHash)
	if err != nil {
		return false, nil
	}
	defer unlock()

	if !s.pendingSubmission(item) {
		return true, nil
	}

	receipt, _, err := s.cfg.Ledger.Claim(ctx, item.spec)
	if err != nil {
		switch contract.PublicError(err).Code {
		case "IDEMPOTENCY_CONFLICT", "STORAGE_LIMIT":
			s.forgetSubmission(item)
			return true, err
		default:
			return false, nil
		}
	}
	if !item.matches(receipt) {
		s.forgetSubmission(item)
		return true, nil
	}
	_, err = s.dispatchSubmission(item, receipt)
	return true, err
}

// Terminal retries retain only a known outcome and never invoke the effect again.
func (s *Coordinator) reconcileTerminal(o Operation, item *operationSubmission) {
	ctx := s.Tasks.CompletionContext()
	retry := func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := s.persistOperation(&o); err == nil || contract.PublicError(err).Code == "OPERATION_STATE_CONFLICT" {
				if item != nil {
					s.forgetSubmission(item)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
	// Known results use the completion drain even after execution has been canceled.
	err := s.Tasks.Start("receipt_reconcile", o.ID, 80, time.Time{}, func(context.Context) { retry() })
	if err == ErrClosed {
		// The originating task is still tracked and can finish this receipt inline.
		retry()
	} else if err != nil && s.cfg.OnBackgroundError != nil {
		s.cfg.OnBackgroundError(err)
	}
}
