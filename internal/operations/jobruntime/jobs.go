package jobruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

// Operation is a durable acceptance receipt, not a protocol request. Canceling
// a REST/MCP call never implicitly stops work already accepted by this service.
type Operation struct {
	ID          string          `json:"id" db:"id"`
	Kind        string          `json:"kind" db:"kind"`
	KeyHash     string          `json:"-" db:"key_hash"`
	Fingerprint string          `json:"-" db:"fingerprint"`
	Status      string          `json:"status" db:"status"`
	ResourceID  string          `json:"resource_id,omitempty" db:"resource_id"`
	RunID       string          `json:"run_id,omitempty" db:"run_id"`
	ErrorCode   string          `json:"error_code,omitempty" db:"error_code"`
	Result      json.RawMessage `json:"result,omitempty" db:"result"`
	CreatedAt   time.Time       `json:"created_at" db:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at" db:"updated_at"`
}

// State keeps the existing uppercase receipt vocabulary at the boundary.
func (o Operation) State() model.JobState {
	switch o.Status {
	case "QUEUED":
		return model.JobQueued
	case "RUNNING":
		return model.JobRunning
	case "COMPLETED":
		return model.JobCompleted
	case "FAILED":
		return model.JobFailed
	case "INTERRUPTED":
		return model.JobInterrupted
	}
	return ""
}

// TransitionSources is also used by the durable store's atomic update guard.
func (o Operation) TransitionSources() []string {
	from := []string{}
	for _, status := range []string{"QUEUED", "RUNNING"} {
		if (Operation{Status: status}).State().CanTransitionTo(o.State()) {
			from = append(from, status)
		}
	}
	return from
}

// Ledger methods reject canceled contexts; mutex waits are not independently interruptible.
type Ledger interface {
	Claim(context.Context, Operation) (*Operation, bool, error)
	Update(context.Context, Operation) error
	Get(context.Context, string) (*Operation, error)
	Lookup(context.Context, string) (*Operation, error)
}

// DurableLedger promises committed receipts that survive a process restart.
type DurableLedger interface {
	Ledger
	PersistentOperations()
}

type MemoryLedger struct {
	mu      sync.Mutex
	records map[string]Operation
	keys    map[string]string
}

func NewMemoryLedger() *MemoryLedger {
	return &MemoryLedger{records: map[string]Operation{}, keys: map[string]string{}}
}
func (m *MemoryLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if id := m.keys[o.KeyHash]; id != "" {
		v := m.records[id]
		if v.Fingerprint != o.Fingerprint || v.Kind != o.Kind {
			return nil, false, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", contract.KindConflict)
		}
		return &v, false, nil
	}
	if len(m.records) >= 4096 {
		return nil, false, contract.Fail("BUSY", "operation history is full", contract.KindBusy)
	}
	m.records[o.ID] = o
	m.keys[o.KeyHash] = o.ID
	return &o, true, nil
}
func (m *MemoryLedger) Update(ctx context.Context, o Operation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	old, exists := m.records[o.ID]
	// Identical terminal receipts can be retried after an uncertain write.
	same := o.State().Terminal() && old.Status == o.Status && old.ResourceID == o.ResourceID &&
		old.ErrorCode == o.ErrorCode && bytes.Equal(old.Result, o.Result)
	if !exists || !old.State().CanTransitionTo(o.State()) && !same {
		return contract.Fail("OPERATION_STATE_CONFLICT", "operation no longer accepts this result", contract.KindConflict)
	}
	m.records[o.ID] = o
	return nil
}
func (m *MemoryLedger) Get(ctx context.Context, id string) (*Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o, ok := m.records[id]
	if !ok {
		return nil, nil
	}
	return &o, nil
}

func (m *MemoryLedger) Lookup(ctx context.Context, hash string) (*Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := m.keys[hash]
	if id == "" {
		return nil, nil
	}
	o := m.records[id]
	return &o, nil
}

// Submit receives an application-owned receipt and execution policy, never raw command arguments.
func (s *Coordinator) Submit(ctx context.Context, in Submission, run Effect, release ...func()) (*Operation, error) {
	var cleanup func()
	if len(release) > 0 {
		cleanup = release[0]
	}
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()
	o := in.Operation
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Finish bounded acceptance even if the caller disconnects during the commit.
	// Otherwise a committed QUEUED receipt could be left without its worker.
	lane, limit := "acceptance", 64
	if in.Control {
		lane, limit = "control_acceptance", 16
	}
	admission, finish, err := s.Tasks.Begin(context.WithoutCancel(ctx), lane, limit, 30*time.Second)
	if err != nil {
		return nil, TaskError(err, contract.Fail("UNAVAILABLE", "service is shutting down", contract.KindUnavailable), contract.Fail("BUSY", "command acceptance capacity reached", contract.KindBusy))
	}
	defer finish()
	admission, unlock, err := s.Tasks.Lock(admission, "operation_acceptance:"+o.KeyHash)
	if err != nil {
		return nil, err
	}
	defer unlock()
	item, registered, err := s.registerSubmission(in, run, cleanup)
	if err != nil {
		// A saturated reconciliation registry still allows inspection of settled retries.
		if contract.PublicError(err).Code == "BUSY" {
			previous, lookupErr := s.cfg.Ledger.Lookup(admission, o.KeyHash)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if previous != nil {
				if previous.Kind != o.Kind || previous.Fingerprint != o.Fingerprint {
					return nil, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", contract.KindConflict)
				}
				if previous.Status != "QUEUED" {
					return previous, nil
				}
			}
		}
		return nil, err
	}
	// The registered closure owns its input lease through ambiguous acceptance.
	if registered {
		cleanup = nil
	}
	// Durable Claim arbitrates duplicates without holding the lifecycle lock.
	accepted, _, err := s.cfg.Ledger.Claim(admission, item.spec)
	if err != nil {
		if contract.PublicError(err).Kind == contract.KindConflict || contract.PublicError(err).Code == "STORAGE_LIMIT" {
			s.forgetSubmission(item)
			return nil, err
		}
		// An uncertain commit needs a bounded read that survives execution cancellation.
		accepted, lookupErr := s.lookupSubmission(o.KeyHash)
		if lookupErr == nil && item.matches(accepted) {
			return s.dispatchSubmission(item, accepted)
		}
		// An empty snapshot cannot rule out a late commit. Shutdown must still settle the claim.
		s.reconcileClaim(item)
		return nil, err
	}
	return s.dispatchSubmission(item, accepted)
}

// Stop commands retain bounded capacity even when long operations fill their pool.
func operationBudget(control bool) (lane string, limit int, timeout time.Duration) {
	if control {
		return "stop_operation", 8, 30 * time.Second
	}
	return "operation", 8, 10 * time.Minute
}

// Only this runner changes accepted operation states and persists terminal receipts.
func (s *Coordinator) runOperation(jobCtx context.Context, o Operation, item *operationSubmission, run Effect, prepare func(context.Context, Operation) (context.Context, error)) (finalized bool) {
	mayFinalize := true
	defer func() {
		if recover() != nil {
			contract.ReportPanic(s.cfg.OnBackgroundError, "accepted operation")
			o.Status, o.ErrorCode = "FAILED", "INTERNAL_ERROR"
		}
		if !mayFinalize {
			finalized = true
			return
		}
		if err := s.persistOperation(&o); err != nil {
			if contract.PublicError(err).Code != "OPERATION_STATE_CONFLICT" {
				s.reconcileTerminal(o, item)
			} else {
				finalized = true
			}
			if s.cfg.OnBackgroundError != nil {
				s.cfg.OnBackgroundError(err)
			}
		} else {
			finalized = true
		}
	}()
	// Release inputs before the terminal write or any retry of its known outcome.
	defer s.releaseSubmissionInputs(item)
	// Application preparation may reject work before its first execution transition.
	if prepare != nil {
		prepared, err := prepare(jobCtx, o)
		if err != nil {
			o.Status, o.ErrorCode = "FAILED", contract.PublicError(err).Code
			return
		}
		jobCtx = prepared
	}
	o.Status, o.UpdatedAt = "RUNNING", time.Now().UTC()
	if err := s.cfg.Ledger.Update(jobCtx, o); err != nil {
		// A competing/recovered owner must not be overwritten by this executor.
		if contract.PublicError(err).Code == "OPERATION_STATE_CONFLICT" {
			mayFinalize = false
			return
		}
		o.Status, o.ErrorCode = "FAILED", "STORAGE_UNAVAILABLE"
		if jobCtx.Err() != nil {
			o.ErrorCode = contract.PublicError(jobCtx.Err()).Code
		}
		return
	}
	id, result, runErr := run(jobCtx)
	if result != nil {
		data, err := s.cfg.EncodeResult(result)
		if err != nil || len(data) > contract.MaxOutputBytes/2 {
			runErr = contract.Fail("OUTPUT_TOO_LARGE", "operation result exceeds preview limit", contract.KindTooLarge)
		} else {
			o.Result = data
		}
	}
	o.ResourceID, o.Status = id, "COMPLETED"
	if runErr != nil {
		o.Status, o.ErrorCode = "FAILED", contract.PublicError(runErr).Code
	}
	return
}

// Retry receipt persistence only: accepted side effects must never be replayed.
func (s *Coordinator) persistOperation(o *Operation) error {
	o.UpdatedAt = time.Now().UTC()
	ctx, cancel := context.WithTimeout(s.Tasks.CompletionContext(), 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = s.cfg.Ledger.Update(ctx, *o); err == nil {
			return nil
		}
		if contract.PublicError(err).Code == "OPERATION_STATE_CONFLICT" {
			break
		}
		if contract.PublicError(err).Code == "STORAGE_LIMIT" && len(o.Result) > 0 {
			o.Result = nil
			if o.ErrorCode == "" {
				o.ErrorCode = "PREVIEW_STORAGE_LIMIT"
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return err
}
