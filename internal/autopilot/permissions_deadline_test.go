package autopilot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
)

// The write commits, but its acknowledgement and optionally the first refresh
// are unavailable. Replaying the receipt must still repair the live deadline.
type approvalOutcomeStore struct {
	*memoryStore
	loseAck     atomic.Bool
	failRefresh bool
	failGet     atomic.Bool
	cancel      context.CancelFunc
	delayGet    atomic.Bool
	blocked     chan struct{}
	release     chan struct{}
}

func (s *approvalOutcomeStore) Save(ctx context.Context, w contract.Write) (contract.Receipt, error) {
	r, err := s.memoryStore.Save(ctx, w)
	if err == nil && w.Receipt.Kind == "constraints_approved" {
		s.failGet.Store(s.failRefresh)
		if s.loseAck.Swap(false) {
			if s.cancel != nil {
				s.cancel()
				return contract.Receipt{}, context.Canceled
			}
			return contract.Receipt{}, errors.New("lost approval acknowledgement")
		}
	}
	return r, err
}

func (s *approvalOutcomeStore) Get(ctx context.Context, id string) (*contract.View, error) {
	if s.failGet.Swap(false) {
		return nil, errors.New("approval refresh unavailable")
	}
	v, err := s.memoryStore.Get(ctx, id)
	if err == nil && s.delayGet.Swap(false) {
		close(s.blocked)
		<-s.release
	}
	return v, err
}

func TestApprovalLostAcknowledgementSynchronizesDeadlineAndKeepsLane(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failRefresh bool
		cancel      bool
	}{{"readable commit", false, false}, {"receipt retry", true, false}, {"cancelled observer", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := foundation(t, true, 1)
			f.service.budgets = &admissionStore{}
			resource := ownedTraffic(t, f)
			bound, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
			if err != nil {
				t.Fatal(err)
			}
			guard := traffic.HTTPGuardFromContext(bound)
			lease, err := f.service.AdmitModel(context.Background(), ModelRequest{TaskID: f.id, BackendID: "local", InputTokens: 1, OutputTokens: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := lease.Complete(ModelUsage{Attempted: true, Estimated: true}); err != nil {
					t.Error("inference lease settlement failed", err)
				}
			}()
			// Keep a pre-update slot active while the new concurrency cap is one.
			release, err := guard.Lane.Enter(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			requestCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &approvalOutcomeStore{memoryStore: f.store, failRefresh: tc.failRefresh}
			store.loseAck.Store(true)
			if tc.cancel {
				store.cancel = cancel
			}
			f.service.store = store
			limits := contract.DefaultLimits()
			limits.DurationSeconds--
			limits.Concurrency = 1
			request := ApproveConstraintsRequest{Command: f.cmd("shorter-deadline"), ConstraintsRef: f.constraints, Limits: limits}
			if _, err = f.service.ApproveConstraints(requestCtx, request); err == nil || tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatal("the unknown write result was replaced", err)
			}
			if guard.Context.Err() == nil {
				t.Fatal("changed deadline retained the old traffic root")
			}
			select {
			case <-lease.Context().Done():
			case <-time.After(time.Second):
				t.Fatal("changed deadline did not cancel admitted inference")
			}
			if _, err = f.service.ApproveConstraints(context.Background(), request); err != nil {
				t.Fatal("the persisted receipt was not recoverable", err)
			}
			if guard.Context.Err() == nil {
				t.Fatal("receipt retry did not retire the old traffic deadline")
			}
			select {
			case <-lease.Context().Done():
			case <-time.After(time.Second):
				t.Fatal("receipt retry did not cancel admitted inference")
			}
			current, err := f.service.TaskContext(context.Background(), f.id)
			if err != nil || current.Err() != nil {
				t.Fatal("updated execution root unavailable", err)
			}
			saved, _ := f.service.Get(context.Background(), f.id)
			if deadline, _ := current.Deadline(); !deadline.Equal(saved.Document.Task.DeadlineAt) {
				t.Fatal("runtime deadline differs from the committed task")
			}
			if _, err = f.service.ApproveConstraints(context.Background(), request); err != nil || current.Err() != nil {
				t.Fatal("repeated receipt cancelled an already-correct root", err)
			}
			rebound, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
			if err != nil || traffic.HTTPGuardFromContext(rebound).Lane != guard.Lane {
				t.Fatal("deadline update replaced the active traffic controller", err)
			}
			wait, cancelWait := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancelWait()
			if second, err := guard.Lane.Enter(wait); err == nil {
				second()
				t.Fatal("deadline update reset an active slot or restored old capacity")
			}
		})
	}
}

// Delay either the write acknowledgement or the following authority snapshot.
// Neither older completion may cancel a root already bound to a newer revision.
type delayedApprovalStore struct {
	*memoryStore
	readDelay bool
	failRead  bool
	armed     atomic.Bool
	delayRead atomic.Bool
	blocked   chan struct{}
	release   chan struct{}
}

func (s *delayedApprovalStore) Save(ctx context.Context, w contract.Write) (contract.Receipt, error) {
	r, err := s.memoryStore.Save(ctx, w)
	if err == nil && w.Receipt.Kind == "constraints_approved" && s.armed.Swap(false) {
		if s.readDelay {
			s.delayRead.Store(true)
		} else {
			close(s.blocked)
			<-s.release
		}
	}
	return r, err
}

func (s *delayedApprovalStore) Get(ctx context.Context, id string) (*contract.View, error) {
	v, err := s.memoryStore.Get(ctx, id)
	if err == nil && s.delayRead.Swap(false) {
		close(s.blocked)
		<-s.release
		if s.failRead {
			return nil, errors.New("delayed approval refresh unavailable")
		}
	}
	return v, err
}

func TestDelayedOlderApprovalKeepsNewerRootAndLaneLimits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readDelay bool
		failRead  bool
	}{{"write acknowledgement", false, false}, {"authority snapshot", true, false}, {"unavailable authority", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := foundation(t, true, 1)
			f.service.budgets = &admissionStore{}
			bound, err := f.service.BindTraffic(context.Background(), f.id, ownedTraffic(t, f), nil)
			if err != nil {
				t.Fatal(err)
			}
			original := traffic.HTTPGuardFromContext(bound)
			store := &delayedApprovalStore{memoryStore: f.store, readDelay: tc.readDelay, failRead: tc.failRead, blocked: make(chan struct{}), release: make(chan struct{})}
			store.armed.Store(true)
			f.service.store = store
			release := sync.OnceFunc(func() { close(store.release) })
			defer release()
			limits := contract.DefaultLimits()
			limits.DurationSeconds++
			limits.Concurrency = 3
			older := ApproveConstraintsRequest{Command: f.cmd("older-approval"), ConstraintsRef: f.constraints, Limits: limits}
			done := make(chan error, 1)
			go func() { _, err := f.service.ApproveConstraints(context.Background(), older); done <- err }()
			select {
			case <-store.blocked:
			case <-time.After(time.Second):
				t.Fatal("older approval did not reach the synchronization point")
			}
			limits.DurationSeconds++
			limits.Concurrency = 1
			if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("newer-approval"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
				t.Fatal(err)
			}
			current, err := f.service.TaskContext(context.Background(), f.id)
			if err != nil || current.Err() != nil || original.Context.Err() == nil {
				t.Fatal("newer approval did not replace the old deadline", err)
			}
			slot, err := original.Lane.Enter(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer slot()
			release()
			if err := <-done; err != nil || current.Err() != nil {
				t.Fatal("delayed older approval cancelled a newer execution root", err)
			}
			if _, err := f.service.ApproveConstraints(context.Background(), older); err != nil || current.Err() != nil {
				t.Fatal("old receipt cancelled a newer execution root", err)
			}
			wait, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if second, err := original.Lane.Enter(wait); err == nil {
				second()
				t.Fatal("old approval restored old concurrency limits")
			}
		})
	}
}

func TestApprovalRefreshFailureFencesOldRootAndPendingRegistration(t *testing.T) {
	for _, existingRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending registration", true: "registered root"}[existingRoot], func(t *testing.T) {
			f := foundation(t, true, 1)
			var original context.Context
			if existingRoot {
				var err error
				original, err = f.service.TaskContext(context.Background(), f.id)
				if err != nil {
					t.Fatal(err)
				}
			}
			store := &approvalOutcomeStore{memoryStore: f.store, failRefresh: true, blocked: make(chan struct{}), release: make(chan struct{})}
			f.service.store = store
			release := sync.OnceFunc(func() { close(store.release) })
			defer release()
			contexts := make(chan context.Context, 1)
			failures := make(chan error, 1)
			if !existingRoot {
				store.delayGet.Store(true)
				go func() {
					root, err := f.service.TaskContext(context.Background(), f.id)
					contexts <- root
					failures <- err
				}()
				select {
				case <-store.blocked:
				case <-time.After(time.Second):
					t.Fatal("context read did not capture the old deadline")
				}
			}
			limits := contract.DefaultLimits()
			limits.DurationSeconds--
			request := ApproveConstraintsRequest{Command: f.cmd("unreadable-approval"), ConstraintsRef: f.constraints, Limits: limits}
			if _, err := f.service.ApproveConstraints(context.Background(), request); err != nil {
				t.Fatal("refresh failure changed the successful command result", err)
			}
			if existingRoot && original.Err() == nil {
				t.Fatal("unreadable authority retained the previous deadline")
			}
			release()
			var current context.Context
			var err error
			if existingRoot {
				current, err = f.service.TaskContext(context.Background(), f.id)
			} else {
				current, err = <-contexts, <-failures
			}
			if err != nil || current == nil || current.Err() != nil {
				t.Fatal("current task root unavailable", err)
			}
			saved, _ := f.service.Get(context.Background(), f.id)
			if deadline, _ := current.Deadline(); !deadline.Equal(saved.Document.Task.DeadlineAt) {
				t.Fatal("stale context read installed the old execution deadline")
			}
		})
	}
}
