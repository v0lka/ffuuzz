package operations

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type lifecycleBatchStore struct {
	BatchStore
	mu                                                     sync.Mutex
	job                                                    model.AnalysisJob
	claimed, claimCanceled, monitorStarted, releaseMonitor chan struct{}
	blockMonitor                                           bool
	reads                                                  atomic.Int32
}

func (s *lifecycleBatchStore) CreateBatch(_ context.Context, j model.AnalysisJob, _ model.AnalysisBatchInput, _, _ string) (*model.AnalysisJob, bool, error) {
	s.mu.Lock()
	s.job = j
	s.mu.Unlock()
	return &j, true, nil
}
func (s *lifecycleBatchStore) ClaimBatchItem(ctx context.Context, _ string) (*model.AnalysisJobItem, error) {
	close(s.claimed)
	<-ctx.Done()
	close(s.claimCanceled)
	return nil, ctx.Err()
}
func (s *lifecycleBatchStore) GetBatch(context.Context, string) (*model.AnalysisJob, error) {
	if s.blockMonitor && s.reads.Add(1) == 1 {
		close(s.monitorStarted)
		<-s.releaseMonitor // Deliberately ignore cancellation until the test releases storage.
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.job
	return &j, nil
}
func (s *lifecycleBatchStore) StopBatch(_ context.Context, _ string, reason, code string, _ bool) (*model.AnalysisJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.job.Terminal() {
		s.job.Status, s.job.ErrorCode, s.job.CancelRequested = reason, code, true
	}
	j := s.job
	return &j, nil
}
func waitBatchSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("batch lifecycle event timed out")
	}
}

func TestBatchLifetimeAndObserverCompletion(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit_cancel", true: "shutdown_waits_for_observer"}[shutdown], func(t *testing.T) {
			store := &lifecycleBatchStore{claimed: make(chan struct{}), claimCanceled: make(chan struct{}), monitorStarted: make(chan struct{}), releaseMonitor: make(chan struct{}), blockMonitor: shutdown}
			release := sync.OnceFunc(func() { close(store.releaseMonitor) })
			s := NewEphemeral(Config{BatchJobs: store, Analyzer: struct{ Analyzer }{}, AnalysisHistory: struct{ AnalysisStore }{}})
			defer func() { release(); _ = s.Close(context.Background()) }()
			caller, cancelCaller := context.WithCancel(context.Background())
			defer cancelCaller()
			job, err := s.StartAnalysisBatch(caller, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "lifetime-batch", model.AnalysisBatchInput{})
			if err != nil {
				t.Fatal(err)
			}
			waitBatchSignal(t, store.claimed)
			cancelCaller()
			select {
			case <-store.claimCanceled:
				t.Fatal("accepted batch inherited request cancellation")
			default:
			}
			if shutdown {
				waitBatchSignal(t, store.monitorStarted)
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				closed := make(chan error, 1)
				go func() { closed <- s.Close(ctx) }()
				if err := awaitTaskResult(t, closed); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("shutdown abandoned an active observer", err)
				}
				waitBatchSignal(t, store.claimCanceled)
				release()
			} else {
				j, err := s.CancelAnalysisBatch(context.Background(), job.ID)
				if err != nil || j.Status != "cancelled" {
					t.Fatal(j, err)
				}
				waitBatchSignal(t, store.claimCanceled)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := s.Close(ctx); err != nil {
				t.Fatal(err)
			}
			j, err := s.BatchJob(context.Background(), job.ID)
			want := "cancelled"
			if shutdown {
				want = "interrupted"
			}
			if err != nil || j.Status != want {
				t.Fatal("terminal batch state changed", j, err)
			}
		})
	}
}

type transientBatchMonitor struct {
	*lifecycleBatchStore
	polled chan struct{}
}

func (s transientBatchMonitor) GetBatch(ctx context.Context, id string) (*model.AnalysisJob, error) {
	switch s.reads.Add(1) {
	case 1:
		return nil, errors.New("temporary read failure")
	case 2:
		close(s.polled)
	}
	return s.lifecycleBatchStore.GetBatch(ctx, id)
}

func TestBatchMonitorSurvivesTransientReadAndStillStops(t *testing.T) {
	store := transientBatchMonitor{&lifecycleBatchStore{claimed: make(chan struct{}), claimCanceled: make(chan struct{})}, make(chan struct{})}
	s := NewEphemeral(Config{BatchJobs: store, Analyzer: struct{ Analyzer }{}, AnalysisHistory: struct{ AnalysisStore }{}})
	defer func() { _ = s.Close(context.Background()) }()
	job, err := s.StartAnalysisBatch(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "transient-batch-read", model.AnalysisBatchInput{})
	if err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, store.claimed)
	waitBatchSignal(t, store.polled)
	if stopped, err := s.CancelAnalysisBatch(context.Background(), job.ID); err != nil || stopped.Status != "cancelled" {
		t.Fatalf("could not cancel active job: %+v, %v", stopped, err)
	}
	waitBatchSignal(t, store.claimCanceled)
}
