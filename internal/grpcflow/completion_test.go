package grpcflow

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// A lost acknowledgement and a rejected write both retry the exact result only.
func TestCampaignCompletionRetriesWithoutRepeatingRPCs(t *testing.T) {
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"temporary", errors.New("terminal acknowledgement unavailable")},
		{"physical_storage", &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL"}},
	} {
		for _, committed := range []bool{false, true} {
			t.Run(failure.name+"/"+map[bool]string{false: "write-failed", true: "acknowledgement-lost"}[committed], func(t *testing.T) {
				s, history, target, in := fixture(t)
				in.MaxRPCs = 3
				retrying, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				t.Cleanup(unblock)
				var attempts, notifications atomic.Int32
				var frozen []byte
				s.OnError = func(error) { notifications.Add(1) }
				s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
					if row.Kind != "campaign" || row.Status == "RUNNING" {
						return nil
					}
					n := attempts.Add(1)
					if n == 1 {
						frozen = bytes.Clone(row.Data)
						if committed {
							if err := history.Save(ctx, row); err != nil {
								return err
							}
						}
						return failure.err
					}
					if !bytes.Equal(row.Data, frozen) {
						return errors.New("completion changed between retries")
					}
					close(retrying)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}}
				started, err := s.Start(context.Background(), in)
				if err != nil {
					t.Fatal(err)
				}
				waitLifecycle(t, retrying)
				s.mu.Lock()
				retained := s.jobs[started.ID] != nil
				s.mu.Unlock()
				if !retained || target.calls.Load() != 3 {
					t.Fatal("completion released admission or repeated target work", retained, target.calls.Load())
				}
				observed, err := s.Campaign(context.Background(), started.ID)
				if err != nil || !committed && observed.Status != "RUNNING" {
					t.Fatal("rejected terminal write was presented as committed", observed, err)
				}
				unblock()
				if err := s.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				finished, err := s.Campaign(context.Background(), started.ID)
				if err != nil || finished.Status != "FINISHED" || finished.CallsIssued != 3 || finished.Stats.Attempts != 3 || attempts.Load() != 2 || notifications.Load() != 1 || target.calls.Load() != 3 {
					t.Fatal("completion did not preserve its outcome", finished, err, attempts.Load(), notifications.Load(), target.calls.Load())
				}
			})
		}
	}
}

// A caller may stop waiting while the service still owns terminal persistence.
func TestCloseCancellationDoesNotDiscardCampaignCompletion(t *testing.T) {
	s, history, target, in := fixture(t)
	in.MaxRPCs = 3
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
		if row.Kind != "campaign" || row.Status == "RUNNING" {
			return nil
		}
		close(entered)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	started, err := s.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	waitLifecycle(t, entered)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal("caller cancellation was not respected", err)
	}
	unblock()
	if err := s.Close(context.Background()); err != nil {
		t.Fatal("completion did not survive the first waiter", err)
	}
	finished, err := s.Campaign(context.Background(), started.ID)
	if err != nil || finished.Status != "FINISHED" || target.calls.Load() != 3 {
		t.Fatal("shutdown changed an already frozen outcome", finished, err, target.calls.Load())
	}
}

// A persistent outage is reported after the owned drain deadline, without leaking jobs.
func TestCompletionOutageBoundsShutdown(t *testing.T) {
	base, history, target, in := fixture(t)
	in.MaxRPCs = 3
	entered := make(chan struct{})
	var first sync.Once
	s := New(&lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
		if row.Kind == "campaign" && row.Status != "RUNNING" {
			first.Do(func() { close(entered) })
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}, base.schemas, target)
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if _, err := s.Start(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	waitLifecycle(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unacknowledged completion was reported as drained", err)
	}
	select {
	case <-s.done:
	default:
		t.Fatal("shutdown returned before joining completion")
	}
	if target.calls.Load() != 3 {
		t.Fatal("terminal persistence repeated RPCs", target.calls.Load())
	}
}

// Retrying reproduction statistics must retain the per-finding execution lock.
func TestReproductionCompletionRetainsFindingLock(t *testing.T) {
	s, history, target, in := fixture(t)
	started, err := s.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	waitCampaign(t, s, started.ID)
	rows, err := s.List(context.Background(), "finding", started.ID, 20, 0)
	if err != nil || len(rows) != 1 {
		t.Fatal("finding fixture unavailable", rows, err)
	}
	retrying, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var attempts atomic.Int32
	s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
		if row.Kind != "finding" {
			return nil
		}
		if attempts.Add(1) == 1 {
			return errors.New("reproduction completion unavailable")
		}
		close(retrying)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	result := make(chan error, 1)
	go func() {
		ok, err := s.Reproduce(context.Background(), rows[0].ID, model.GRPCReplayTLS{})
		if err == nil && !ok {
			err = errors.New("finding did not reproduce")
		}
		result <- err
	}()
	waitLifecycle(t, retrying)
	if _, err := s.Reproduce(context.Background(), "{"+rows[0].ID+"}", model.GRPCReplayTLS{}); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatal("new reproduction overtook its pending predecessor", err)
	}
	unblock()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	finding, err := s.Finding(context.Background(), rows[0].ID)
	if err != nil || finding.ReproductionCalls != 9 || finding.ReproductionStats.Attempts != 9 || target.calls.Load() != 21 || attempts.Load() != 2 {
		t.Fatal("reproduction counters were lost or RPCs repeated", finding, err, target.calls.Load())
	}
}

// An accepted finding owns its evidence and counter even after a lost database ACK.
func TestFindingCompletionRetriesEvidenceWithoutRepeatingRPCs(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "write-rejected", true: "acknowledgement-lost"}[committed], func(t *testing.T) {
			s, history, target, in := fixture(t)
			var attempts atomic.Int32
			var frozen []byte
			var identity string
			s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
				if row.Kind != "finding" {
					return nil
				}
				if attempts.Add(1) == 1 {
					frozen, identity = bytes.Clone(row.Data), row.ID
					if committed {
						if err := history.Save(ctx, row); err != nil {
							return err
						}
					}
					return errors.New("finding acknowledgement unavailable")
				}
				if !bytes.Equal(frozen, row.Data) || identity != row.ID {
					return model.ErrGRPCIdentityConflict
				}
				return nil
			}}
			started, err := s.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			result := waitCampaign(t, s, started.ID)
			rows, err := s.List(context.Background(), "finding", started.ID, 20, 0)
			if err != nil || result.Status != "FINISHED" || result.Findings != 1 || len(rows) != 1 || attempts.Load() != 2 || target.calls.Load() != 12 {
				t.Fatal("finding or accounting was lost, or RPCs repeated", result, err, len(rows), attempts.Load(), target.calls.Load())
			}
		})
	}
}

// Known identity conflicts fail promptly instead of retaining the completion lane.
func TestCompletionDoesNotRetryIdentityConflict(t *testing.T) {
	s, history, target, in := fixture(t)
	in.MaxRPCs = 3
	var attempts, notifications atomic.Int32
	s.OnError = func(error) { notifications.Add(1) }
	s.history = &lifecycleHistory{memoryHistory: history, save: func(_ context.Context, row model.GRPCObject) error {
		if row.Kind == "campaign" && row.Status != "RUNNING" {
			attempts.Add(1)
			return model.ErrGRPCIdentityConflict
		}
		return nil
	}}
	if _, err := s.Start(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("permanent conflict retained shutdown", err)
	}
	if attempts.Load() != 1 || notifications.Load() != 1 || target.calls.Load() > 3 {
		t.Fatal(attempts.Load(), notifications.Load(), target.calls.Load())
	}
}
