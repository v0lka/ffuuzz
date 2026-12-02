package crawler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// Hooks block storage without holding the fake's own data lock.
type lifecycleJobs struct {
	mu     sync.Mutex
	rows   map[string]model.CrawlJob
	create func(context.Context, model.CrawlJob) error
	update func(context.Context, model.CrawlJob) error
}

func (s *lifecycleJobs) Create(ctx context.Context, job model.CrawlJob) error {
	if s.create != nil {
		if err := s.create(ctx, job); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.rows[job.ID] = cloneJob(job)
	s.mu.Unlock()
	return nil
}

func (s *lifecycleJobs) Update(ctx context.Context, job model.CrawlJob) error {
	if s.update != nil {
		if err := s.update(ctx, job); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if _, exists := s.rows[job.ID]; exists {
		s.rows[job.ID] = cloneJob(job)
	}
	s.mu.Unlock()
	return nil
}

func (s *lifecycleJobs) GetByID(_ context.Context, id string) (*model.CrawlJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	copy := cloneJob(job)
	return &copy, nil
}

func (*lifecycleJobs) RecoverInterrupted(context.Context) error { return nil }

func waitLifecycleSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("crawl lifecycle signal was delayed")
	}
}

func closeLifecycleService(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Error(err)
	}
}

// Slow creation cannot hold the manager lock or evade shutdown ownership.
func TestCrawlPendingCreateDoesNotBlockExistingWorkOrShutdown(t *testing.T) {
	for _, lateCommit := range []bool{false, true} {
		t.Run(map[bool]string{false: "cooperative_create", true: "late_create_commit"}[lateCommit], func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			var creates, executions atomic.Int32
			var pendingID string
			jobs := &lifecycleJobs{rows: make(map[string]model.CrawlJob), create: func(ctx context.Context, job model.CrawlJob) error {
				if creates.Add(1) != 2 {
					return nil
				}
				pendingID = job.ID
				close(entered)
				if lateCommit {
					<-release
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			}}
			running, canceled := make(chan struct{}), make(chan struct{})
			proxy := func(ctx context.Context, _ model.CrawlConfig, _ func(context.Context, *http.Request) error, _ func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
				executions.Add(1)
				close(running)
				<-ctx.Done()
				close(canceled)
				return nil, ctx.Err()
			}
			s := New(jobs, nil, proxy, "", zerolog.Nop())
			t.Cleanup(func() { unblock(); closeLifecycleService(t, s) })
			cfg := model.CrawlConfig{TargetURL: "http://example.test"}
			first, err := s.Start(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			waitLifecycleSignal(t, running)
			pending := make(chan error, 1)
			go func() { _, err := s.Start(context.Background(), cfg); pending <- err }()
			waitLifecycleSignal(t, entered)

			// Reading an existing job remains independent of a blocked create.
			read := make(chan error, 1)
			go func() { _, err := s.Get(context.Background(), first.ID); read <- err }()
			select {
			case err := <-read:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Error("pending create blocked another job's status")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err = s.Close(ctx)
			select {
			case <-canceled:
			default:
				t.Error("shutdown waited for create before canceling active crawl")
			}
			if lateCommit && !errors.Is(err, context.DeadlineExceeded) || !lateCommit && err != nil {
				t.Error("shutdown lost ownership or deadline", err)
			}
			unblock()
			select {
			case err := <-pending:
				if !errors.Is(err, context.Canceled) {
					t.Fatal("pending startup was accepted after shutdown", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("pending startup was not released")
			}
			closeLifecycleService(t, s)
			if executions.Load() != 1 {
				t.Fatal("late startup reached the target")
			}
			if lateCommit {
				job, err := jobs.GetByID(context.Background(), pendingID)
				if err != nil || job == nil || job.Status != model.CrawlStopped || job.CompletedAt == nil || !job.Partial {
					t.Fatal("late commit left an orphaned queued job", job, err)
				}
			}
		})
	}
}

// A pending status write cannot prevent reads or delivery of cancellation.
func TestCrawlStatusWriteKeepsReadsAndCancellationResponsive(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var block atomic.Bool
	jobs := &lifecycleJobs{rows: make(map[string]model.CrawlJob), update: func(_ context.Context, _ model.CrawlJob) error {
		if block.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return nil
	}}
	running, canceled := make(chan struct{}), make(chan struct{})
	s := New(jobs, nil, func(ctx context.Context, _ model.CrawlConfig, _ func(context.Context, *http.Request) error, _ func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
		close(running)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}, "", zerolog.Nop())
	t.Cleanup(func() { unblock(); closeLifecycleService(t, s) })
	job, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	waitLifecycleSignal(t, running)
	s.mu.Lock()
	r := s.active[job.ID]
	s.mu.Unlock()
	block.Store(true)
	written := make(chan struct{})
	go func() { r.change(func(j *model.CrawlJob) { j.Stats.Visited++ }); close(written) }()
	waitLifecycleSignal(t, entered)
	read := make(chan *model.CrawlJob, 1)
	go func() { value, _ := s.Get(context.Background(), job.ID); read <- value }()
	select {
	case snapshot := <-read:
		if snapshot == nil || snapshot.Stats.Visited != 1 {
			t.Error("read lost the in-memory snapshot", snapshot)
		}
	case <-time.After(time.Second):
		t.Error("status write held the read lock")
	}
	stopped := make(chan error, 1)
	go func() { _, err := s.Stop(context.Background(), job.ID); stopped <- err }()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Error("stop waited for storage before canceling the crawl")
	}
	unblock()
	waitLifecycleSignal(t, written)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not finish")
	}
	closeLifecycleService(t, s)
	final, err := jobs.GetByID(context.Background(), job.ID)
	if err != nil || final.Status != model.CrawlStopped || final.CompletedAt == nil || final.Stats.Visited != 1 {
		t.Fatal("outdated snapshot overwrote final state", final, err)
	}
}

// Reservation limits include slow creates, so moving storage outside mu stays bounded.
func TestCrawlCapacityIncludesPendingCreates(t *testing.T) {
	entered := make(chan struct{}, 4)
	jobs := &lifecycleJobs{rows: make(map[string]model.CrawlJob), create: func(ctx context.Context, _ model.CrawlJob) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	s := New(jobs, nil, nil, "", zerolog.Nop())
	t.Cleanup(func() { closeLifecycleService(t, s) })
	results := make(chan error, 4)
	cfg := model.CrawlConfig{TargetURL: "http://example.test"}
	for range 4 {
		go func() { _, err := s.Start(context.Background(), cfg); results <- err }()
	}
	for range 4 {
		waitLifecycleSignal(t, entered)
	}
	if _, err := s.Start(context.Background(), cfg); !errors.Is(err, ErrBusy) {
		t.Fatal("pending create escaped the four-job bound", err)
	}
	closeLifecycleService(t, s)
	for range 4 {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// A terminal write outage retains capacity and the original result until storage recovers.
func TestCrawlCompletionRetriesWithoutRepeatingTraffic(t *testing.T) {
	var unavailable atomic.Bool
	unavailable.Store(true)
	failed := make(chan struct{})
	notify := sync.OnceFunc(func() { close(failed) })
	jobs := &lifecycleJobs{rows: make(map[string]model.CrawlJob), update: func(_ context.Context, job model.CrawlJob) error {
		if job.CompletedAt != nil && unavailable.Load() {
			notify()
			return errors.New("storage offline")
		}
		return nil
	}}
	var calls atomic.Int32
	s := New(jobs, nil, func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
		calls.Add(1)
		return nil, errors.New("fixture execution failure")
	}, "", zerolog.Nop())
	t.Cleanup(func() { unavailable.Store(false); closeLifecycleService(t, s) })
	job, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	waitLifecycleSignal(t, failed)
	observed, err := s.Get(context.Background(), job.ID)
	if err != nil || observed.Status != model.CrawlFailed || observed.CompletedAt == nil {
		t.Fatal("terminal snapshot was lost", observed, err)
	}
	s.mu.Lock()
	retained := s.active[job.ID] != nil
	s.mu.Unlock()
	if !retained {
		t.Fatal("failed completion released its owner")
	}
	// Caller timeout cannot abandon the result; a later Close joins the same drain.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	unavailable.Store(false)
	closeLifecycleService(t, s)
	saved, err := jobs.GetByID(context.Background(), job.ID)
	if err != nil || saved.Status != observed.Status || saved.CompletedAt == nil || !saved.CompletedAt.Equal(*observed.CompletedAt) || calls.Load() != 1 {
		t.Fatal("completion retried external work or changed its outcome", saved, err, calls.Load())
	}
}

type uncertainCrawlCreate struct{ *lifecycleJobs }

func (s uncertainCrawlCreate) Create(ctx context.Context, job model.CrawlJob) error {
	if err := s.lifecycleJobs.Create(ctx, job); err != nil {
		return err
	}
	return errors.New("lost insert acknowledgement")
}

// A committed startup with a lost acknowledgement is finalized without sending traffic.
func TestCrawlUncertainCreateHasOwnedTerminalCleanup(t *testing.T) {
	jobs := uncertainCrawlCreate{&lifecycleJobs{rows: make(map[string]model.CrawlJob)}}
	var calls atomic.Int32
	s := New(jobs, nil, func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
		calls.Add(1)
		return nil, nil
	}, "", zerolog.Nop())
	if _, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test"}); err == nil {
		t.Fatal("uncertain create was reported as known")
	}
	closeLifecycleService(t, s)
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	if len(jobs.rows) != 1 || calls.Load() != 0 {
		t.Fatal("accepted receipt was lost or traffic started")
	}
	for _, job := range jobs.rows {
		if job.Status != model.CrawlStopped || job.CompletedAt == nil {
			t.Fatal("orphaned queued receipt", job)
		}
	}
}
