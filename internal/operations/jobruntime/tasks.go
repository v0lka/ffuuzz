package jobruntime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/operations/contract"
)

// TaskSet owns admission, cancellation and completion across every task kind.
type TaskSet struct {
	mu               sync.Mutex
	ctx              context.Context
	cancel           context.CancelFunc
	progressCtx      context.Context
	cancelProgress   context.CancelFunc
	closed           bool
	active           map[string]int
	locks            map[string]*taskLock
	cancels          map[string]context.CancelFunc
	interruptions    map[string]map[*taskCancellation]struct{}
	interrupting     map[string]int
	wg               sync.WaitGroup
	closeOnce        sync.Once
	done             chan struct{}
	completionCtx    context.Context
	cancelCompletion context.CancelFunc
	closeErr         error
}

// Named synchronous work remains tracked until its owner actually returns.
type taskCancellation struct{ cancel context.CancelFunc }

type taskLock struct {
	gate chan struct{}
	refs int
}

var (
	ErrClosed = errors.New("task admission closed")
	ErrBusy   = errors.New("task capacity reached")
)

func NewTaskSet() *TaskSet {
	ctx, cancel := context.WithCancel(context.Background())
	progress, cancelProgress := context.WithCancel(ctx)
	completionCtx, cancelCompletion := context.WithCancel(context.Background())
	return &TaskSet{ctx: ctx, cancel: cancel, progressCtx: progress, cancelProgress: cancelProgress,
		completionCtx: completionCtx, cancelCompletion: cancelCompletion,
		active: make(map[string]int), locks: make(map[string]*taskLock), cancels: make(map[string]context.CancelFunc), done: make(chan struct{})}
}

// Reserve under the shutdown lock; storage and callbacks always run outside it.
func (t *TaskSet) acquire(kind string, limit int) (func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || kind == "progress" && t.progressCtx.Err() != nil {
		return nil, ErrClosed
	}
	if limit > 0 && t.active[kind] >= limit {
		return nil, ErrBusy
	}
	t.active[kind]++
	t.wg.Add(1)
	return sync.OnceFunc(func() {
		t.mu.Lock()
		t.active[kind]--
		t.mu.Unlock()
		t.wg.Done()
	}), nil
}

// Reads follow their caller; accepted jobs explicitly use the service context.
func (t *TaskSet) Begin(ctx context.Context, kind string, limit int, timeout time.Duration) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	release, err := t.acquire(kind, limit)
	if err != nil {
		return nil, nil, err
	}
	parent := t.ctx
	if kind == "progress" {
		parent = t.progressCtx
	}
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	stop := context.AfterFunc(parent, cancel)
	return ctx, sync.OnceFunc(func() { stop(); cancel(); release() }), nil
}

// Register preparation before acquiring its resource lock, including waiting starts.
func (t *TaskSet) BeginInterruptible(ctx context.Context, key string) (context.Context, func(), error) {
	ctx, finish, err := t.Begin(ctx, "preparation", 0, 0)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	forget := t.registerInterruption(key, cancel)
	return ctx, sync.OnceFunc(func() { cancel(); forget(); finish() }), nil
}

// Preparation and queued commands share cancellation registrations and cleanup.
func (t *TaskSet) registerInterruption(key string, cancel context.CancelFunc) func() {
	registration := &taskCancellation{cancel: cancel}
	t.mu.Lock()
	if t.interruptions == nil {
		t.interruptions = make(map[string]map[*taskCancellation]struct{})
	}
	if t.interruptions[key] == nil {
		t.interruptions[key] = make(map[*taskCancellation]struct{})
	}
	t.interruptions[key][registration] = struct{}{}
	// A pending stop also cancels work registered after its initial interruption.
	if t.interrupting[key] > 0 {
		cancel()
	}
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		delete(t.interruptions[key], registration)
		if len(t.interruptions[key]) == 0 {
			delete(t.interruptions, key)
		}
		t.mu.Unlock()
	}
}

// Keep cancellation active until stop releases its lifecycle lock. Reference
// counts prevent one of several concurrent stops from reopening edits early.
func (t *TaskSet) InterruptWhile(key string) (bool, func()) {
	t.mu.Lock()
	if t.interrupting == nil {
		t.interrupting = make(map[string]int)
	}
	t.interrupting[key]++
	registrations := t.interruptions[key]
	for registration := range registrations {
		registration.cancel()
	}
	interrupted := len(registrations) > 0
	t.mu.Unlock()
	return interrupted, sync.OnceFunc(func() {
		t.mu.Lock()
		t.interrupting[key]--
		if t.interrupting[key] == 0 {
			delete(t.interrupting, key)
		}
		t.mu.Unlock()
	})
}

// Serialize one resource without blocking unrelated resources or shutdown.
func (t *TaskSet) Lock(ctx context.Context, key string) (context.Context, func(), error) {
	ctx, finish, err := t.Begin(ctx, "control", 0, 0)
	if err != nil {
		return nil, nil, err
	}
	unlock, err := t.lock(ctx, key)
	if err != nil {
		finish()
		return nil, nil, err
	}
	return ctx, sync.OnceFunc(func() { unlock(); finish() }), nil
}

// Already tracked tasks can keep key exclusion during the completion drain.
func (t *TaskSet) lock(ctx context.Context, key string) (func(), error) {
	t.mu.Lock()
	entry := t.locks[key]
	if entry == nil {
		entry = &taskLock{gate: make(chan struct{}, 1)}
		t.locks[key] = entry
	}
	entry.refs++
	t.mu.Unlock()
	forget := func() {
		t.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(t.locks, key)
		}
		t.mu.Unlock()
	}
	select {
	case entry.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-entry.gate
			forget()
			return nil, err
		}
		return func() { <-entry.gate; forget() }, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}

// start owns the complete background lifetime, including final persistence.
func (t *TaskSet) Start(kind, id string, limit int, deadline time.Time, run func(context.Context)) error {
	return t.StartInterruptible(kind, id, limit, deadline, "", run)
}

// Register before launching, so an immediate stop also reaches an unstarted job.
func (t *TaskSet) StartInterruptible(kind, id string, limit int, deadline time.Time, interruption string, run func(context.Context)) error {
	release, err := t.acquire(kind, limit)
	if err != nil {
		return err
	}
	// Receipt reconciliation follows runtime ownership rather than an effect timeout.
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline.IsZero() {
		ctx, cancel = context.WithCancel(t.ctx)
	} else {
		ctx, cancel = context.WithDeadline(t.ctx, deadline)
	}
	forget := func() {}
	if interruption != "" {
		forget = t.registerInterruption(interruption, cancel)
	}
	key := kind + ":" + id
	t.mu.Lock()
	t.cancels[key] = cancel
	t.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			forget()
			t.mu.Lock()
			delete(t.cancels, key)
			t.mu.Unlock()
			release()
		}()
		run(ctx)
	}()
	return nil
}

func (t *TaskSet) CancelTask(kind, id string) {
	t.mu.Lock()
	cancel := t.cancels[kind+":"+id]
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// control applies the same identity, serialization and shutdown rules to commands.
func (s *Coordinator) Control(ctx context.Context, resource, id string) (context.Context, func(), error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, nil, contract.Fail("INVALID_ID", "a valid UUID is required", contract.KindInvalid)
	}
	ctx, finish, err := s.Tasks.Lock(ctx, resource+":"+parsed.String())
	return ctx, finish, TaskError(err, contract.Fail("UNAVAILABLE", "service is shutting down", contract.KindUnavailable), nil)
}

// Close admission and deliver cancellation without waiting for accepted work.
func (t *TaskSet) BeginShutdown() {
	t.mu.Lock()
	t.closed = true
	t.cancel()
	t.closeOnce.Do(func() {
		// Execution stops immediately; completed results retain a separate drain budget.
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stop := context.AfterFunc(drain, t.cancelCompletion)
		go func() {
			t.wg.Wait()
			t.closeErr = drain.Err()
			stop()
			cancel()
			t.cancelCompletion()
			close(t.done)
		}()
	})
	t.mu.Unlock()
}

func (t *TaskSet) Close(ctx context.Context) error {
	t.BeginShutdown()
	select {
	case <-t.done:
		return t.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Keep endpoint-specific public errors while sharing admission mechanics.
func TaskError(err, closed, busy error) error {
	if errors.Is(err, ErrClosed) {
		return closed
	}
	if errors.Is(err, ErrBusy) {
		return busy
	}
	return err
}

// One coordinator owns shutdown admission for every role.
func (s *Coordinator) Close(ctx context.Context) error {
	err := s.Tasks.Close(ctx)
	s.submissionsMu.Lock()
	unresolved := len(s.submissions) > 0
	s.submissionsMu.Unlock()
	if unresolved {
		return errors.Join(err, errors.New("operation receipt reconciliation is incomplete"))
	}
	return err
}

func (s *Coordinator) BeginShutdown() { s.Tasks.BeginShutdown() }

// DatabaseDrainDone closes once accepted work finishes or its completion budget expires.
func (s *Coordinator) DatabaseDrainDone() <-chan struct{} {
	return s.Tasks.CompletionContext().Done()
}

// Contexts expose lifetime observation without exposing task registries or locks.
func (t *TaskSet) Context() context.Context           { return t.ctx }
func (t *TaskSet) CompletionContext() context.Context { return t.completionCtx }
func (t *TaskSet) ProgressContext() context.Context   { return t.progressCtx }
func (t *TaskSet) StopProgress()                      { t.cancelProgress() }

// StopProgress ends observers without cancelling accepted jobs.
func (s *Coordinator) StopProgress() { s.Tasks.StopProgress() }
