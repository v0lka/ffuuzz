package autopilot

import (
	"context"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

// AttemptRunner consumes only an already bound context and exact run count.
// CLI prepares its opaque input; the task package retains no artifact/model type.
type AttemptRunner func(context.Context, int) (contract.AttemptResult, error)

type AttemptPorts struct {
	Prepare func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error)
	// CredentialRefs resolves copied authority once for a claimed lifecycle;
	// role arguments and repeated Start observations never select credentials.
	CredentialRefs func(context.Context, contract.ReproductionAttempt) ([]string, error)
}

type StartAttemptRequest struct {
	TaskID, AttemptID string
	CredentialRefs    []string
}

type AttemptHost struct {
	service *TaskService
	ports   AttemptPorts
}

type attemptLifecycle struct {
	active         bool // guarded by service.mu, through actual I/O exit
	settling       bool // only this lifecycle's counted control lease may reconcile
	cancel         context.CancelFunc
	done           chan struct{}
	claimID        string
	credentialRefs []string
}

type attemptLifecycleKey struct{}

func NewAttemptHost(service *TaskService, ports AttemptPorts) (*AttemptHost, error) {
	if service == nil || ports.Prepare == nil {
		return nil, contract.ErrInvalid
	}
	return &AttemptHost{service: service, ports: ports}, nil
}

// Start observes or schedules an existing reservation. It never adopts a running
// orphan for execution. Observer cancellation after registration affects only
// that observation; Get/Wait continue to read the authoritative attempt journal.
func (h *AttemptHost) Start(ctx context.Context, req StartAttemptRequest) (*contract.ReproductionAttempt, error) {
	s := h.service
	record, err := s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
	if err != nil {
		return nil, err
	}
	refs := append([]string(nil), req.CredentialRefs...)
	key := req.TaskID + "/" + req.AttemptID
	if record.State.Terminal() {
		s.mu.Lock()
		_, pending := s.attemptSettlements[key]
		binding, lifecycle := s.attemptTraffic[key], s.attemptRuns[key]
		quiescent := (binding == nil || !binding.active) && (lifecycle == nil || !lifecycle.active)
		s.mu.Unlock()
		if record.Epoch == s.epoch && quiescent && (pending || binding != nil) {
			return s.ReconcileReproductionAttempt(ctx, ExecuteAttemptRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, ClaimID: record.ClaimID})
		}
		return record, nil
	}
	// A configured trusted resolver is the single source of credential selection.
	// The public role never supplies these references; legacy trusted callers may
	// still pass explicit references when no resolver is installed.
	if h.ports.CredentialRefs != nil && req.CredentialRefs != nil {
		return nil, public(contract.ErrConflict)
	}
	s.mu.Lock()
	existing := s.attemptRuns[key]
	if existing != nil && !reflect.DeepEqual(existing.credentialRefs, refs) {
		s.mu.Unlock()
		return nil, public(contract.ErrConflict)
	}
	s.mu.Unlock()
	if existing != nil {
		return record, nil
	}
	if record.State != contract.AttemptReserved {
		return s.ReconcileReproductionAttempt(ctx, ExecuteAttemptRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, ClaimID: record.ClaimID})
	}
	root, err := s.TaskContext(ctx, req.TaskID)
	if err != nil {
		return nil, err
	}
	work, finish, err := s.begin(root)
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithCancel(work)
	if err := ctx.Err(); err != nil {
		cancel()
		finish()
		return nil, public(err)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		finish()
		return nil, public(contract.ErrClosed)
	}
	if existing = s.attemptRuns[key]; existing != nil {
		matches := reflect.DeepEqual(existing.credentialRefs, refs)
		s.mu.Unlock()
		cancel()
		finish()
		if !matches {
			return nil, public(contract.ErrConflict)
		}
		return s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
	}
	// A reconciliation fence and lifecycle registration share this lock. Even
	// a stale reserved read cannot start preparation behind that fence.
	if s.attemptTraffic[key] != nil {
		s.mu.Unlock()
		cancel()
		finish()
		return nil, public(contract.ErrConflict)
	}
	// Reserve bounded room for the safe outcome of each accepted lifecycle.
	if len(s.attemptRuns)+len(s.attemptSettlements) >= 128 {
		s.mu.Unlock()
		cancel()
		finish()
		return nil, public(contract.ErrLimit)
	}
	if s.attemptRuns == nil {
		s.attemptRuns = map[string]*attemptLifecycle{}
	}
	run := &attemptLifecycle{active: true, cancel: cancel, done: make(chan struct{}), claimID: uuid.NewString(), credentialRefs: refs}
	s.attemptRuns[key] = run
	s.mu.Unlock()
	go func() {
		defer finish()
		defer cancel()
		defer func() {
			s.mu.Lock()
			delete(s.attemptRuns, key)
			close(run.done)
			s.mu.Unlock()
		}()
		h.execute(context.WithValue(work, attemptLifecycleKey{}, run), req.TaskID, req.AttemptID, run)
	}()
	return s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
}

func (s *TaskService) checkAttemptLifecycle(ctx context.Context, taskID, attemptID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.attemptRuns[taskID+"/"+attemptID]; run != nil && ctx.Value(attemptLifecycleKey{}) != run {
		return contract.ErrConflict
	}
	return nil
}

func (h *AttemptHost) execute(ctx context.Context, taskID, attemptID string, run *attemptLifecycle) {
	s := h.service
	lease := &controlLease{service: s}
	lease.active.Store(true)
	defer lease.active.Store(false)
	var runErr error
	owned := false
	defer func() {
		if recover() != nil {
			runErr = contract.ErrRoleUnavailable
		}
		// Keep outside reconciliation fenced until the known outcome has been
		// published and this owner's metadata cleanup has finished.
		defer func() {
			s.mu.Lock()
			run.active = false
			s.mu.Unlock()
		}()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cleanup = context.WithValue(cleanup, controlLeaseKey{}, lease)
		cleanup = context.WithValue(cleanup, attemptLifecycleKey{}, run)
		record, err := s.GetReproductionAttempt(cleanup, taskID, attemptID)
		if err != nil {
			s.markTrafficUncertain(taskID)
			return
		}
		req := ExecuteAttemptRequest{TaskID: taskID, AttemptID: attemptID, ClaimID: record.ClaimID}
		if !record.State.Terminal() && owned && record.ClaimID == run.claimID && runErr != nil && !errors.Is(runErr, contract.ErrInterrupted) {
			state, result := failedAttemptExecution(record.Runs, runErr)
			s.retainAttemptSettlement(req, state, result)
		}
		s.mu.Lock()
		run.settling = true
		s.mu.Unlock()
		if _, err := s.ReconcileReproductionAttempt(cleanup, req); err != nil {
			s.markTrafficUncertain(taskID)
		}
	}()
	record, err := h.claim(ctx, lease, taskID, attemptID, run)
	if err != nil {
		runErr = err
		return
	}
	owned = true
	if runErr = ctx.Err(); runErr != nil {
		return
	}
	refs := append([]string(nil), run.credentialRefs...)
	if h.ports.CredentialRefs != nil {
		resolved, err := h.ports.CredentialRefs(ctx, *record)
		if err != nil {
			runErr = err
			return
		}
		// Own the resolver result before preparation. Do not change the original
		// Start request retained on run: identical retries only observe this worker.
		refs = append([]string{}, resolved...)
		if !fuzzerCredentials(refs) {
			runErr = contract.ErrInvalid
			return
		}
		if runErr = ctx.Err(); runErr != nil {
			return
		}
	}
	runner, err := h.ports.Prepare(ctx, *record)
	if err != nil {
		runErr = err
		return
	}
	if runner == nil {
		runErr = contract.ErrRoleUnavailable
		return
	}
	if runErr = ctx.Err(); runErr != nil {
		return
	}
	_, runErr = s.ExecuteReproductionAttempt(ctx, ExecuteAttemptRequest{TaskID: taskID, AttemptID: attemptID, ClaimID: run.claimID, CredentialRefs: refs}, runner)
}

func (h *AttemptHost) claim(ctx context.Context, lease *controlLease, taskID, attemptID string, run *attemptLifecycle) (*contract.ReproductionAttempt, error) {
	s := h.service
	var last error
	for retry := 0; retry < 5 && ctx.Err() == nil; retry++ {
		view, err := s.Get(ctx, taskID)
		if err != nil {
			return nil, err
		}
		_, claimErr := s.claimReproductionAttempt(ctx, AttemptRequest{Command: Command{TaskID: taskID, Key: "attempt-start/" + attemptID, ExpectedRevision: view.Document.Task.Revision}, AttemptID: attemptID}, run.claimID)
		// Only this worker's preselected nonce proves ownership after lost ack.
		// A running row or a receipt by itself never authorizes another dispatch.
		confirm, cancel := context.WithTimeout(context.Background(), time.Second)
		confirm = context.WithValue(confirm, controlLeaseKey{}, lease)
		record, readErr := s.GetReproductionAttempt(confirm, taskID, attemptID)
		cancel()
		if readErr != nil {
			return nil, readErr
		}
		if record.State == contract.AttemptRunning && record.ClaimID == run.claimID && record.Epoch == s.epoch {
			return record, nil
		}
		if record.State != contract.AttemptReserved {
			return nil, contract.ErrInterrupted
		}
		if !errors.Is(claimErr, contract.ErrConflict) {
			if claimErr == nil {
				claimErr = contract.ErrInterrupted
			}
			return nil, claimErr
		}
		last = claimErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, last
}
