package operations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type actionCampaignStore struct {
	CampaignStore
}

func (actionCampaignStore) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	status := model.CampaignCreated
	if id == "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
		status = model.CampaignRunning
	}
	return &model.Campaign{ID: id, Status: status, Config: model.CampaignConfig{
		Target: model.TargetURL{BaseURL: "http://example.invalid"},
		Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000},
	}}, nil
}

type blockingCampaignRunner struct {
	entered chan struct{}
	starts  atomic.Int32
}

func (r *blockingCampaignRunner) StartCampaign(ctx context.Context, _ *model.Campaign) error {
	if r.starts.Add(1) == 1 {
		close(r.entered)
	}
	<-ctx.Done()
	return ctx.Err()
}
func (*blockingCampaignRunner) StopCampaign(context.Context, string) error { return nil }

func awaitTaskResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("task did not complete")
		return nil
	}
}

// Slow preparation may serialize its own campaign, never another campaign or shutdown.
func TestCampaignTaskIsolationAndShutdown(t *testing.T) {
	runner := &blockingCampaignRunner{entered: make(chan struct{})}
	s := NewEphemeral(Config{Campaigns: actionCampaignStore{}, Runner: runner})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	first := make(chan error, 1)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	go func() { err := s.startCampaign(context.Background(), id); first <- err }()
	select {
	case <-runner.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("campaign did not enter startup")
	}
	unrelated := make(chan error, 1)
	go func() {
		err := s.stopCampaign(context.Background(), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
		unrelated <- err
	}()
	if err := awaitTaskResult(t, unrelated); err != nil {
		t.Fatal("unrelated campaign was blocked", err)
	}
	// UUID spelling must not bypass serialization for the same resource.
	waitCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	second := make(chan error, 1)
	go func() { err := s.startCampaign(waitCtx, strings.ToUpper(id)); second <- err }()
	if err := awaitTaskResult(t, second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("waiting caller cancellation lost", err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
	defer closeCancel()
	if err := s.Close(closeCtx); err != nil {
		t.Fatal("slow startup delayed shutdown", err)
	}
	if err := awaitTaskResult(t, first); !errors.Is(err, context.Canceled) || runner.starts.Load() != 1 {
		t.Fatal("startup was not canceled exactly once", err, runner.starts.Load())
	}
	if err := s.startCampaign(context.Background(), id); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal("campaign accepted after shutdown", err)
	}
}

type waitingClaimLedger struct {
	*MemoryLedger
	entered           chan struct{}
	release           chan struct{}
	commitAfterCancel bool
}

func (l *waitingClaimLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	close(l.entered)
	if l.commitAfterCancel {
		<-l.release
		// Model a storage commit that completes despite cancellation.
		return l.MemoryLedger.Claim(context.Background(), o)
	}
	<-ctx.Done()
	return nil, false, ctx.Err()
}

func TestShutdownDuringDurableAcceptance(t *testing.T) {
	for _, lateCommit := range []bool{false, true} {
		t.Run(map[bool]string{false: "canceled_without_confirmed_outcome", true: "commit_after_cancellation"}[lateCommit], func(t *testing.T) {
			ledger := &waitingClaimLedger{MemoryLedger: NewMemoryLedger(), entered: make(chan struct{}), release: make(chan struct{}), commitAfterCancel: lateCommit}
			s := NewEphemeral(Config{Ledger: ledger})
			release := sync.OnceFunc(func() { close(ledger.release) })
			defer func() { release(); _ = s.Close(context.Background()) }()
			var runs atomic.Int32
			submitted := make(chan error, 1)
			go func() {
				o, err := s.Submit(context.Background(), "pending", "test", nil, func(context.Context) (string, error) { runs.Add(1); return "", nil })
				if lateCommit && err == nil && (o.Status != "INTERRUPTED" || o.ErrorCode != "SHUTDOWN") {
					err = errors.New("late commit was not recorded as interrupted")
				}
				submitted <- err
			}()
			<-ledger.entered
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			closed := make(chan error, 1)
			go func() { closed <- s.Close(ctx) }()
			err := awaitTaskResult(t, closed)
			if lateCommit {
				release()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("shutdown ignored its deadline", err)
				}
				if err := awaitTaskResult(t, submitted); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "receipt reconciliation is incomplete") {
					t.Fatal("a canceled claim without a confirmed outcome reported successful shutdown", err)
				}
				if err := awaitTaskResult(t, submitted); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			if err := s.Close(context.Background()); (err == nil) != lateCommit {
				t.Fatal("repeated shutdown changed the receipt outcome", err)
			}
			if runs.Load() != 0 {
				t.Fatal("shutdown executed an unaccepted side effect")
			}
			if lateCommit {
				o, err := s.LookupRequest(context.Background(), "pending", "test", nil)
				if err != nil || o == nil || o.Status != "INTERRUPTED" {
					t.Fatal("interruption receipt was not persisted", o, err)
				}
			}
		})
	}
}

func TestConcurrentOperationKeysExecuteOnce(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	start := make(chan struct{})
	entered := make(chan struct{}, 32)
	results := make(chan *Operation, 32)
	errs := make(chan error, 32)
	var runs atomic.Int32
	for range 32 {
		go func() {
			<-start
			o, err := s.Submit(context.Background(), "shared", "test", nil, func(ctx context.Context) (string, error) {
				runs.Add(1)
				entered <- struct{}{}
				<-ctx.Done()
				return "", ctx.Err()
			})
			results <- o
			errs <- err
		}()
	}
	close(start)
	var id string
	for range 32 {
		o := <-results
		if err := <-errs; err != nil || o == nil {
			t.Fatal(o, err)
		}
		if id != "" && id != o.ID {
			t.Fatal("duplicate acceptance produced a different receipt")
		}
		id = o.ID
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("accepted operation did not start")
	}
	if err := s.Close(context.Background()); err != nil || runs.Load() != 1 {
		t.Fatal("duplicate side effect", err, runs.Load())
	}
}

type pendingBatchStore struct {
	BatchStore
	entered chan struct{}
	release chan struct{}
	job     model.AnalysisJob
	claims  atomic.Int32
}

func (s *pendingBatchStore) CreateBatch(_ context.Context, j model.AnalysisJob, _ model.AnalysisBatchInput, _, _ string) (*model.AnalysisJob, bool, error) {
	close(s.entered)
	<-s.release
	s.job = j
	return &j, true, nil
}
func (s *pendingBatchStore) StopBatch(_ context.Context, id, status, code string, interrupted bool) (*model.AnalysisJob, error) {
	if id != s.job.ID || !interrupted {
		return nil, errors.New("unexpected shutdown transition")
	}
	s.job.Status, s.job.ErrorCode = status, code
	return &s.job, nil
}
func (s *pendingBatchStore) ClaimBatchItem(context.Context, string) (*model.AnalysisJobItem, error) {
	s.claims.Add(1)
	return nil, nil
}

// Even a batch committed after cancellation must receive a terminal state without running.
func TestShutdownDuringBatchAcceptance(t *testing.T) {
	store := &pendingBatchStore{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(store.release) })
	s := NewEphemeral(Config{BatchJobs: store, Analyzer: struct{ Analyzer }{}, AnalysisHistory: struct{ AnalysisStore }{}})
	defer func() { release(); _ = s.Close(context.Background()) }()
	submitted := make(chan error, 1)
	go func() {
		job, err := s.StartAnalysisBatch(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "pending-batch", model.AnalysisBatchInput{})
		if err == nil && (job == nil || job.Status != "interrupted" || job.ErrorCode != "SHUTDOWN") {
			err = errors.New("late batch commit was not interrupted")
		}
		submitted <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("batch did not enter storage")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- s.Close(ctx) }()
	if err := awaitTaskResult(t, closed); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown did not respect its deadline", err)
	}
	release()
	if err := awaitTaskResult(t, submitted); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err != nil || store.claims.Load() != 0 {
		t.Fatal("late batch started work during shutdown", err, store.claims.Load())
	}
}

func TestOperationCapacityPreservesDuplicateReceipts(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	started := make(chan struct{}, 8)
	var effects atomic.Int32
	run := func(ctx context.Context) (string, error) {
		effects.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	var first *Operation
	for i := range 8 {
		o, err := s.Submit(context.Background(), fmt.Sprint("capacity-", i), "test", nil, run)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = o
		}
	}
	for range 8 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("accepted work did not start")
		}
	}
	overflow, err := s.Submit(context.Background(), "overflow", "test", nil, run)
	if err != nil || overflow == nil || overflow.Status != "FAILED" || overflow.ErrorCode != "BUSY" {
		t.Fatal("capacity did not produce a terminal receipt", overflow, err)
	}
	stored, err := s.Operation(context.Background(), overflow.ID)
	if err != nil || !stored.UpdatedAt.Equal(overflow.UpdatedAt) || stored.Status != overflow.Status {
		t.Fatal("returned and durable receipts diverged", stored, overflow, err)
	}
	repeat, err := s.Submit(context.Background(), "capacity-0", "test", nil, run)
	if err != nil || repeat == nil || repeat.ID != first.ID {
		t.Fatal("duplicate lookup was rejected at capacity", repeat, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil || effects.Load() != 8 {
		t.Fatal("capacity or duplicate acceptance repeated work", err, effects.Load())
	}
}
