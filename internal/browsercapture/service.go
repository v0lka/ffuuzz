package browsercapture

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"ffuuzz/internal/model"
)

type Options struct {
	ProfileRoot    string
	Duration       time.Duration
	MaxRequests    int64
	WriteTimeout   time.Duration
	ForbiddenPorts []int
}

// Service owns one process/proxy/profile until writers and terminal state settle.
type Service struct {
	store    Store
	launcher Launcher
	proxy    ProxyFactory
	opts     Options
	mu       sync.Mutex
	closed   bool
	active   *captureRun
	last     *captureRun
	poisoned bool
}

type captureRun struct {
	svc           *Service
	id            string
	cfg           model.BrowserCaptureConfig
	prepare       context.Context
	cancelPrepare context.CancelFunc
	launching     bool
	mu            sync.Mutex
	session       model.BrowserCaptureSession
	admitted      chan struct{}
	acceptErr     error
	done          chan struct{}
	stop          chan struct{}
	stopOnce      sync.Once
	writers       sync.WaitGroup
	slots         chan struct{}
	finishErr     error
}

func New(store Store, launcher Launcher, proxy ProxyFactory, opts Options) *Service {
	if opts.Duration <= 0 {
		opts.Duration = time.Hour
	}
	if opts.MaxRequests <= 0 {
		opts.MaxRequests = 10000
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 5 * time.Second
	}
	return &Service{store: store, launcher: launcher, proxy: proxy, opts: opts}
}

func (s *Service) Availability(ctx context.Context) model.BrowserAvailability {
	s.mu.Lock()
	unavailable := s.closed || s.poisoned || s.last != nil && s.last.snapshot().FinalizationPending
	s.mu.Unlock()
	if unavailable {
		return model.BrowserAvailability{Code: "BROWSER_CAPTURE_UNAVAILABLE"}
	}
	if s.launcher == nil || s.proxy == nil {
		return model.BrowserAvailability{Code: "BROWSER_CAPTURE_UNAVAILABLE"}
	}
	return s.launcher.Check(ctx)
}

// Client-selected UUIDs make retries address one durable launch, never a new process.
func (s *Service) Start(ctx context.Context, in model.BrowserCaptureConfig) (*model.BrowserCaptureSession, error) {
	cfg, err := Normalize(in)
	if err != nil {
		return nil, err
	}
	if s.store == nil || s.launcher == nil || s.proxy == nil {
		return nil, fail("BROWSER_CAPTURE_UNAVAILABLE")
	}
	s.mu.Lock()
	if r := s.active; r != nil && r.id == cfg.ID {
		if !reflect.DeepEqual(r.cfg, cfg) {
			s.mu.Unlock()
			return nil, fail("BROWSER_CAPTURE_CONFLICT")
		}
		s.mu.Unlock()
		return s.observeStart(ctx, r)
	}
	last := s.last
	s.mu.Unlock()
	if last != nil && last.id == cfg.ID && last.snapshot().FinalizationPending {
		if !reflect.DeepEqual(last.cfg, cfg) {
			return nil, fail("BROWSER_CAPTURE_CONFLICT")
		}
		return last.snapshot(), nil
	}
	old, err := s.store.Get(ctx, cfg.ID)
	if err != nil {
		return nil, err
	}
	if old != nil {
		if !reflect.DeepEqual(old.BrowserCaptureConfig, cfg) {
			return nil, fail("BROWSER_CAPTURE_CONFLICT")
		}
		return old, nil
	}
	s.mu.Lock()
	if s.closed || s.poisoned || s.last != nil && s.last.snapshot().FinalizationPending {
		s.mu.Unlock()
		return nil, fail("BROWSER_CAPTURE_UNAVAILABLE")
	}
	if r := s.active; r != nil {
		s.mu.Unlock()
		if r.id == cfg.ID {
			return s.Start(ctx, cfg)
		}
		return nil, fail("BROWSER_CAPTURE_BUSY")
	}
	now := time.Now().UTC()
	prepare, cancelPrepare := context.WithCancel(context.Background())
	r := &captureRun{svc: s, id: cfg.ID, cfg: cfg, prepare: prepare, cancelPrepare: cancelPrepare, session: model.BrowserCaptureSession{BrowserCaptureConfig: cfg, CreatedAt: now, BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "starting", UpdatedAt: now}}, admitted: make(chan struct{}), done: make(chan struct{}), stop: make(chan struct{}), slots: make(chan struct{}, 8)}
	s.active = r
	s.mu.Unlock()
	go r.execute()
	return s.observeStart(ctx, r)
}

func (s *Service) Get(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r := s.active
	if r == nil && s.last != nil && s.last.id == id && s.last.snapshot().FinalizationPending {
		r = s.last
	}
	s.mu.Unlock()
	if r != nil && r.id == id {
		// A live snapshot can acknowledge Start only after admission has settled.
		select {
		case <-r.admitted:
			snapshot := r.snapshot()
			if r.acceptErr == nil || snapshot.FinalizationPending {
				return snapshot, nil
			}
		default:
		}
	}
	if s.store == nil {
		return nil, fail("BROWSER_CAPTURE_UNAVAILABLE")
	}
	out, err := s.store.Get(ctx, id)
	if err == nil && out == nil {
		err = fail("BROWSER_CAPTURE_NOT_FOUND")
	}
	return out, err
}

func (s *Service) List(ctx context.Context, limit, offset int) (model.BrowserCaptureSessionsPage, error) {
	if err := pagination(limit, offset); err != nil {
		return model.BrowserCaptureSessionsPage{}, err
	}
	if s.store == nil {
		return model.BrowserCaptureSessionsPage{}, fail("BROWSER_CAPTURE_UNAVAILABLE")
	}
	page, err := s.store.List(ctx, limit, offset)
	if err != nil {
		return page, err
	}
	s.mu.Lock()
	r := s.active
	if r == nil && s.last != nil && s.last.snapshot().FinalizationPending {
		r = s.last
	}
	s.mu.Unlock()
	if r != nil {
		snapshot := r.snapshot()
		for i := range page.Items {
			if page.Items[i].ID == snapshot.ID {
				page.Items[i] = *snapshot
			}
		}
	}
	return page, nil
}

func (s *Service) Recordings(ctx context.Context, id string, limit, offset int) (model.BrowserCaptureRecordingsPage, error) {
	if err := pagination(limit, offset); err != nil {
		return model.BrowserCaptureRecordingsPage{}, err
	}
	if _, err := s.Get(ctx, id); err != nil {
		return model.BrowserCaptureRecordingsPage{}, err
	}
	return s.store.Recordings(ctx, id, limit, offset)
}

// Stop closes in-memory admission before any SQL, quota reservation or writer wait.
func (s *Service) Stop(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r := s.active
	s.mu.Unlock()
	if r != nil && r.id == id {
		r.requestStop("USER_STOP")
		// Stop cancels preparation immediately, then waits for a truthful receipt.
		select {
		case <-r.admitted:
			snapshot := r.snapshot()
			if r.acceptErr == nil || snapshot.FinalizationPending {
				return snapshot, nil
			}
			if errors.Is(r.acceptErr, model.ErrStorageLimit) {
				return nil, fail("BROWSER_CAPTURE_NOT_FOUND")
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Get(ctx, id)
}

func (s *Service) BeginShutdown() {
	s.mu.Lock()
	s.closed = true
	r := s.active
	s.mu.Unlock()
	if r != nil {
		r.requestStop("APPLICATION_EXIT")
	}
}

func (s *Service) HasActiveWork() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active != nil || s.poisoned || s.last != nil && s.last.snapshot().FinalizationPending
}

func (s *Service) Activity() []model.TrafficActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.active
	if run == nil {
		run = s.last
	}
	if run == nil {
		return nil
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	phase := run.session.Status
	switch {
	case run.session.FinalizationPending || s.poisoned:
		phase = "attention"
	case phase == "flushing" || run == s.active && run.session.CompletedAt != nil:
		phase = "saving"
	}
	switch phase {
	case "starting", "running", "stopping", "saving", "attention":
		return []model.TrafficActivity{{ID: run.id, Kind: "browser", Phase: phase}}
	default:
		return nil
	}
}

func (s *Service) Close(ctx context.Context) error {
	s.BeginShutdown()
	s.mu.Lock()
	r := s.active
	if r == nil {
		r = s.last
	}
	s.mu.Unlock()
	if r == nil {
		return nil
	}
	select {
	case <-r.done:
		return r.finishErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
