package crawler

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"ffuuzz/internal/browserinstall"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/temoto/robotstxt"
)

type JobStore interface {
	Create(context.Context, model.CrawlJob) error
	Update(context.Context, model.CrawlJob) error
	GetByID(context.Context, string) (*model.CrawlJob, error)
	RecoverInterrupted(context.Context) error
}

type RecordingStore interface {
	AppendCrawlSession(context.Context, string, model.RecordingSession) (string, error)
}

// ProxyFactory is wired by CLI, keeping certificate/proxy infrastructure out of
// the job manager. Every outbound request passes gate, including browser XHR.
type ProxyFactory func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error)

type ProxyEndpoint struct {
	URL       string
	TLSConfig *tls.Config
	// BrowserSPKI identifies the proxy leaf keys, held for this job's lifetime.
	BrowserSPKI []string
	Close       func(context.Context) error
}

type Service struct {
	mu               sync.Mutex
	active           map[string]*run
	starting         map[string]context.CancelFunc
	wg               sync.WaitGroup
	closeOnce        sync.Once
	done             chan struct{}
	closed           bool
	jobs             JobStore
	recordings       RecordingStore
	proxy            ProxyFactory
	logger           zerolog.Logger
	browserPath      string
	completionCtx    context.Context
	cancelCompletion context.CancelFunc
	closeErr         error
}

func New(jobs JobStore, recordings RecordingStore, proxy ProxyFactory, browserPath string, logger zerolog.Logger) *Service {
	completionCtx, cancelCompletion := context.WithCancel(context.Background())
	return &Service{active: make(map[string]*run), starting: make(map[string]context.CancelFunc), done: make(chan struct{}), jobs: jobs, recordings: recordings, proxy: proxy, browserPath: browserPath, logger: logger, completionCtx: completionCtx, cancelCompletion: cancelCompletion}
}

func (s *Service) Recover(ctx context.Context) error { return s.jobs.RecoverInterrupted(ctx) }

func (s *Service) Activity() []model.TrafficActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]model.TrafficActivity, 0, len(s.starting)+len(s.active))
	for id := range s.starting {
		items = append(items, model.TrafficActivity{ID: id, Kind: "crawl", Phase: "starting"})
	}
	for id, r := range s.active {
		r.mu.Lock()
		status, completed := r.job.Status, r.job.CompletedAt != nil
		r.mu.Unlock()
		var phase string
		switch {
		case completed:
			phase = "saving"
		case status == model.CrawlQueued:
			phase = "starting"
		case status == model.CrawlStopping || status == model.CrawlFailed:
			phase = "stopping"
		default:
			phase = "running"
		}
		items = append(items, model.TrafficActivity{ID: id, Kind: "crawl", Phase: phase})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

func (s *Service) Start(ctx context.Context, c model.CrawlConfig) (*model.CrawlJob, error) {
	c, err := Normalize(c)
	if err != nil {
		return nil, err
	}
	// Reserve startup under the manager lock; storage never owns that lock.
	now := time.Now().UTC()
	job := model.CrawlJob{ID: uuid.NewString(), TargetURL: redactedURL(c.TargetURL), Mode: c.Mode, Status: model.CrawlQueued, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}}
	jobCtx, cancel := context.WithTimeout(context.Background(), time.Duration(c.DurationSec)*time.Second)
	r := &run{svc: s, cfg: c, job: job, ctx: jobCtx, cancel: cancel, robots: make(map[string]*robotstxt.Group)}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return nil, fmt.Errorf("crawler is shutting down")
	}
	if len(s.active)+len(s.starting) >= 4 {
		s.mu.Unlock()
		cancel()
		return nil, ErrBusy
	}
	s.starting[job.ID] = cancel
	s.wg.Add(1)
	s.mu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			cancel()
			s.mu.Lock()
			delete(s.starting, job.ID)
			s.mu.Unlock()
			s.wg.Done()
		}
	}()

	// Shutdown cancels pending creates; accepted execution is independent of its caller.
	createCtx, cancelCreate := context.WithCancel(ctx)
	stopCreate := context.AfterFunc(jobCtx, cancelCreate)
	defer func() { stopCreate(); cancelCreate() }()
	// Detection belongs to this tracked startup and cannot silently change browsers later.
	if c.Mode == "browser" {
		r.browser, err = browserinstall.Crawler(createCtx, s.browserPath)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %w", ErrBrowserUnavailable, err)
		}
		if !r.browser.Verified {
			s.logger.Warn().Str("crawl_id", job.ID).Msg("crawl browser publisher is not verified; the configured executable is trusted by the operator")
		}
	}
	if err := s.jobs.Create(createCtx, job); err != nil {
		if !errors.Is(err, model.ErrStorageLimit) {
			// A lost INSERT acknowledgement needs a terminal receipt, never a crawl retry.
			// Transfer the existing reservation so shutdown also owns this cleanup.
			accepted = true
			go func() {
				defer s.wg.Done()
				defer func() { s.mu.Lock(); delete(s.starting, job.ID); s.mu.Unlock() }()
				r.stopStartup()
			}()
		}
		return nil, fmt.Errorf("create crawl job: %w", err)
	}
	s.mu.Lock()
	stopped := s.closed || jobCtx.Err() != nil || ctx.Err() != nil
	if !stopped {
		delete(s.starting, job.ID)
		s.active[job.ID] = r
		accepted = true
	}
	s.mu.Unlock()
	if stopped {
		// A late commit still needs a terminal receipt and must never start traffic.
		r.stopStartup()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := jobCtx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("crawler is shutting down")
	}
	go func() { defer s.wg.Done(); r.execute() }()
	copy := cloneJob(job)
	return &copy, nil
}

// Startup may have committed before cancellation was acknowledged by the store.
func (r *run) stopStartup() {
	r.cancel()
	r.change(func(j *model.CrawlJob) {
		now := time.Now().UTC()
		j.Status = model.CrawlStopped
		j.Partial = true
		j.CompletedAt = &now
	})
}

var ErrBusy = errors.New("at most four simultaneous crawl jobs")

var ErrBrowserUnavailable = errors.New("crawl browser is unavailable")

var ErrRequestLimit = errors.New("crawl request limit reached")

func (s *Service) Get(ctx context.Context, id string) (*model.CrawlJob, error) {
	// Preserve legacy store keys while canonicalizing every valid UUID alias.
	if parsed, err := uuid.Parse(id); err == nil {
		id = parsed.String()
	}
	s.mu.Lock()
	r := s.active[id]
	s.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		job := cloneJob(r.job)
		r.mu.Unlock()
		return &job, nil
	}
	return s.jobs.GetByID(ctx, id)
}

func (s *Service) Stop(ctx context.Context, id string) (*model.CrawlJob, error) {
	// Active jobs and persisted UUID rows must use the same textual identity.
	if parsed, err := uuid.Parse(id); err == nil {
		id = parsed.String()
	}
	s.mu.Lock()
	r := s.active[id]
	cancelStartup := s.starting[id]
	s.mu.Unlock()
	if r == nil {
		// Pending creation belongs to this manager even before its row is readable.
		if cancelStartup != nil {
			cancelStartup()
		}
		return s.jobs.GetByID(ctx, id)
	}
	// Cancellation must not wait behind a queued or slow status write.
	r.cancel()
	r.change(func(j *model.CrawlJob) {
		if j.Status == model.CrawlQueued || j.Status == model.CrawlRunning {
			j.Status = model.CrawlStopping
		}
	})
	r.mu.Lock()
	job := cloneJob(r.job)
	r.mu.Unlock()
	return &job, nil
}

// Shutdown fences admission and waits for startup, execution and final writes.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	for _, cancel := range s.starting {
		cancel()
	}
	for _, r := range s.active {
		r.cancel()
	}
	s.closeOnce.Do(func() {
		// Drain accepted results within one service-owned budget, even if an observer leaves.
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stop := context.AfterFunc(drain, s.cancelCompletion)
		go func() {
			s.wg.Wait()
			s.closeErr = drain.Err()
			stop()
			cancel()
			s.cancelCompletion()
			close(s.done)
		}()
	})
	s.mu.Unlock()
	select {
	case <-s.done:
		return s.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DatabaseDrainDone closes when final writes finish or their completion budget expires.
func (s *Service) DatabaseDrainDone() <-chan struct{} { return s.completionCtx.Done() }
