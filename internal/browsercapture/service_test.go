package browsercapture

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type captureTestStore struct {
	mu          sync.Mutex
	rows        map[string]model.BrowserCaptureSession
	creates     atomic.Int64
	create      func(context.Context) error
	created     func(context.Context, model.BrowserCaptureSession) error
	get         func(context.Context, string)
	getError    func(context.Context, string) error
	update      func(context.Context, string, model.BrowserCaptureProgress) error
	append      func(context.Context, model.RecordingSession) error
	appendedIDs []string
}

func (s *captureTestStore) Create(ctx context.Context, row model.BrowserCaptureSession) (*model.BrowserCaptureSession, bool, error) {
	s.creates.Add(1)
	if s.create != nil {
		if err := s.create(ctx); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	if old, ok := s.rows[row.ID]; ok {
		copy := copySession(old)
		s.mu.Unlock()
		return &copy, false, nil
	}
	s.rows[row.ID] = copySession(row)
	copy := copySession(row)
	s.mu.Unlock()
	if s.created != nil {
		if err := s.created(ctx, copy); err != nil {
			return nil, false, err
		}
	}
	return &copy, true, nil
}

func (s *captureTestStore) Get(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	if s.get != nil {
		s.get(ctx, id)
	}
	if s.getError != nil {
		if err := s.getError(ctx, id); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	copy := copySession(row)
	return &copy, nil
}

func (s *captureTestStore) List(context.Context, int, int) (model.BrowserCaptureSessionsPage, error) {
	return model.BrowserCaptureSessionsPage{}, nil
}

func (s *captureTestStore) GetForSettlement(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	return s.Get(ctx, id)
}

func (s *captureTestStore) Append(ctx context.Context, _ string, recording model.RecordingSession) error {
	s.mu.Lock()
	s.appendedIDs = append(s.appendedIDs, recording.ID)
	s.mu.Unlock()
	if s.append != nil {
		return s.append(ctx, recording)
	}
	return nil
}

func (s *captureTestStore) Recordings(context.Context, string, int, int) (model.BrowserCaptureRecordingsPage, error) {
	return model.BrowserCaptureRecordingsPage{}, nil
}

func (s *captureTestStore) Update(ctx context.Context, id string, progress model.BrowserCaptureProgress) error {
	if s.update != nil {
		return s.update(ctx, id, progress)
	}
	s.saveProgress(id, progress)
	return nil
}

func (s *captureTestStore) saveProgress(id string, progress model.BrowserCaptureProgress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[id]
	row.BrowserCaptureProgress = progress
	s.rows[id] = copySession(row)
}

func (s *captureTestStore) Recover(context.Context) error { return nil }

type captureTestProcess struct {
	done      chan struct{}
	once      sync.Once
	mu        sync.Mutex
	err       error
	exited    bool
	stop      func(context.Context) error
	stopCalls atomic.Int64
}

func newCaptureTestProcess() *captureTestProcess {
	return &captureTestProcess{done: make(chan struct{})}
}
func (p *captureTestProcess) Done() <-chan struct{} { return p.done }
func (p *captureTestProcess) Err() error            { p.mu.Lock(); defer p.mu.Unlock(); return p.err }
func (p *captureTestProcess) Exited() bool          { p.mu.Lock(); defer p.mu.Unlock(); return p.exited }
func (p *captureTestProcess) exit(err error) {
	p.once.Do(func() {
		p.mu.Lock()
		p.err, p.exited = err, true
		p.mu.Unlock()
		close(p.done)
	})
}
func (p *captureTestProcess) Stop(ctx context.Context) error {
	p.stopCalls.Add(1)
	if p.stop != nil {
		return p.stop(ctx)
	}
	p.exit(nil)
	return nil
}

type captureTestLauncher struct {
	check   func(context.Context) model.BrowserAvailability
	start   func(context.Context, LaunchOptions) (Process, error)
	process *captureTestProcess
	checks  atomic.Int64
	starts  atomic.Int64
	options chan LaunchOptions
}

func (l *captureTestLauncher) Check(ctx context.Context) model.BrowserAvailability {
	l.checks.Add(1)
	if l.check != nil {
		return l.check(ctx)
	}
	return model.BrowserAvailability{Available: true, Code: "AVAILABLE"}
}
func (l *captureTestLauncher) Start(ctx context.Context, options LaunchOptions) (Process, error) {
	l.starts.Add(1)
	l.options <- options
	if l.start != nil {
		return l.start(ctx, options)
	}
	return l.process, nil
}

type captureCallbacks struct {
	gate   func(context.Context, *http.Request) error
	record func(model.Exchange, *url.URL) error
}

type captureHarness struct {
	service   *Service
	store     *captureTestStore
	launcher  *captureTestLauncher
	process   *captureTestProcess
	callbacks chan captureCallbacks
	closeCode string
}

func newCaptureHarness(t *testing.T, configure func(*captureHarness, *Options)) *captureHarness {
	t.Helper()
	h := &captureHarness{store: &captureTestStore{rows: make(map[string]model.BrowserCaptureSession)}, process: newCaptureTestProcess(), callbacks: make(chan captureCallbacks, 8)}
	h.launcher = &captureTestLauncher{process: h.process, options: make(chan LaunchOptions, 8)}
	opts := Options{ProfileRoot: t.TempDir(), WriteTimeout: time.Minute}
	if configure != nil {
		configure(h, &opts)
	}
	proxy := func(_ context.Context, _ model.BrowserCaptureConfig, gate func(context.Context, *http.Request) error, record func(model.Exchange, *url.URL) error) (*Endpoint, error) {
		h.callbacks <- captureCallbacks{gate: gate, record: record}
		return &Endpoint{URL: "http://127.0.0.1:23456", Close: func(context.Context) error { return nil }}, nil
	}
	h.service = New(h.store, h.launcher, proxy, opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := h.service.Close(ctx); err != nil {
			var public *Error
			if h.closeCode != "" && errors.As(err, &public) && public.Code == h.closeCode {
				return
			}
			// Only the explicit stuck-process case expects cleanup to fail.
			if h.process.stop == nil || h.process.Exited() {
				t.Error(err)
			}
		}
	})
	return h
}

func waitCaptureValue[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("capture lifecycle did not advance")
		var zero T
		return zero
	}
}

func awaitCaptureStatus(t *testing.T, service *Service, id, status string) *model.BrowserCaptureSession {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		row, err := service.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == status {
			return row
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("capture never reached %s: %+v", status, row)
		}
	}
}

func joinCapture(t *testing.T, service *Service, id string) *model.BrowserCaptureSession {
	t.Helper()
	service.mu.Lock()
	r := service.active
	if r == nil || r.id != id {
		r = service.last
	}
	service.mu.Unlock()
	if r != nil && r.id == id {
		waitCaptureValue(t, r.done)
	}
	row, err := service.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func startCapture(t *testing.T, h *captureHarness, id string) captureCallbacks {
	t.Helper()
	if _, err := h.service.Start(context.Background(), captureConfig(id)); err != nil {
		t.Fatal(err)
	}
	callbacks := waitCaptureValue(t, h.callbacks)
	awaitCaptureStatus(t, h.service, id, "running")
	return callbacks
}

func captureRequest(t *testing.T, raw string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func expectCaptureCode(t *testing.T, err error, code string) {
	t.Helper()
	var public *Error
	if !errors.As(err, &public) || public.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}

func TestCaptureDefaultsRemainBounded(t *testing.T) {
	service := New(nil, nil, nil, Options{})
	if service.opts.Duration != time.Hour || service.opts.MaxRequests != 10000 || service.opts.WriteTimeout != 5*time.Second {
		t.Fatal("unexpected default capture limits", service.opts)
	}
}

func TestCaptureCommandIdentityAndStaleStop(t *testing.T) {
	h := newCaptureHarness(t, nil)
	startCapture(t, h, captureID)
	if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
		t.Fatal(err)
	}
	changed := captureConfig(captureID)
	changed.TargetURL = "https://target.test/changed"
	_, err := h.service.Start(context.Background(), changed)
	expectCaptureCode(t, err, "BROWSER_CAPTURE_CONFLICT")
	_, err = h.service.Start(context.Background(), captureConfig(secondCaptureID))
	expectCaptureCode(t, err, "BROWSER_CAPTURE_BUSY")
	if h.launcher.starts.Load() != 1 || h.store.creates.Load() != 1 {
		t.Fatal("retry launched or accepted another process")
	}
	if _, err := h.service.Stop(context.Background(), captureID); err != nil {
		t.Fatal(err)
	}
	joinCapture(t, h.service, captureID)
	second := newCaptureTestProcess()
	h.launcher.start = func(context.Context, LaunchOptions) (Process, error) { return second, nil }
	startCapture(t, h, secondCaptureID)
	if _, err := h.service.Stop(context.Background(), captureID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.Done():
		t.Fatal("stale Stop affected the new process")
	default:
	}
	if row := awaitCaptureStatus(t, h.service, secondCaptureID, "running"); row.Reason != "" {
		t.Fatal("stale command changed the new session", row)
	}
}

func TestCaptureObserverCancellationDoesNotCancelAcceptance(t *testing.T) {
	entered, allow := make(chan context.Context, 1), make(chan struct{})
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.create = func(ctx context.Context) error {
			entered <- ctx
			select {
			case <-allow:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	defer close(allow)
	observer, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := h.service.Start(observer, captureConfig(captureID)); result <- err }()
	owned := waitCaptureValue(t, entered)
	cancel()
	if err := waitCaptureValue(t, result); !errors.Is(err, context.Canceled) {
		t.Fatal("observer did not cancel", err)
	}
	if owned.Err() != nil {
		t.Fatal("observer canceled owned acceptance", owned.Err())
	}
	allow <- struct{}{}
	if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
		t.Fatal("retry did not observe accepted work", err)
	}
	awaitCaptureStatus(t, h.service, captureID, "running")
	if h.launcher.starts.Load() != 1 || h.store.creates.Load() != 1 {
		t.Fatal("retry duplicated accepted work")
	}
}

func TestCaptureGetDoesNotAcknowledgeAnUncommittedStart(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.create = func(ctx context.Context) error {
			close(entered)
			select {
			case <-release:
				return model.ErrStorageLimit
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	defer close(release)
	result := make(chan error, 1)
	go func() { _, err := h.service.Start(context.Background(), captureConfig(captureID)); result <- err }()
	waitCaptureValue(t, entered)

	// The launch is reserved in memory, but there is no durable session yet.
	row, err := h.service.Get(context.Background(), captureID)
	expectCaptureCode(t, err, "BROWSER_CAPTURE_NOT_FOUND")
	if row != nil {
		t.Fatal("provisional Start returned a session", row)
	}
	release <- struct{}{}
	if err := waitCaptureValue(t, result); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("start did not report the known quota rejection", err)
	}
	_, err = h.service.Get(context.Background(), captureID)
	expectCaptureCode(t, err, "BROWSER_CAPTURE_NOT_FOUND")
	if h.launcher.starts.Load() != 0 {
		t.Fatal("an uncommitted Start launched a process")
	}
}

func TestCaptureStopSettlesPendingAdmissionWithoutLaunching(t *testing.T) {
	for _, quotaRejected := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored", true: "quota-rejected"}[quotaRejected], func(t *testing.T) {
			entered, release := make(chan context.Context, 1), make(chan struct{})
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				h.store.create = func(ctx context.Context) error {
					entered <- ctx
					select {
					case <-release:
						if quotaRejected {
							return model.ErrStorageLimit
						}
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			})
			defer close(release)
			startResult := make(chan error, 1)
			go func() { _, err := h.service.Start(context.Background(), captureConfig(captureID)); startResult <- err }()
			admission := waitCaptureValue(t, entered)
			h.service.mu.Lock()
			r := h.service.active
			h.service.mu.Unlock()

			// The Stop latch closes before admission settles, without canceling the SQL call.
			stopResult := make(chan error, 1)
			go func() { _, err := h.service.Stop(context.Background(), captureID); stopResult <- err }()
			waitCaptureValue(t, r.stop)
			if admission.Err() != nil {
				t.Fatal("Stop canceled the admission context", admission.Err())
			}
			select {
			case err := <-stopResult:
				t.Fatal("Stop answered before admission settled", err)
			default:
			}
			release <- struct{}{}
			startErr, stopErr := waitCaptureValue(t, startResult), waitCaptureValue(t, stopResult)
			if quotaRejected {
				if !errors.Is(startErr, model.ErrStorageLimit) {
					t.Fatal("Start did not retain the quota rejection", startErr)
				}
				expectCaptureCode(t, stopErr, "BROWSER_CAPTURE_NOT_FOUND")
				waitCaptureValue(t, r.done)
				if h.service.HasActiveWork() {
					t.Fatal("a known rejection left the runtime blocked")
				}
			} else {
				if startErr != nil || stopErr != nil {
					t.Fatal("durable Start and Stop did not settle", startErr, stopErr)
				}
				row := joinCapture(t, h.service, captureID)
				if row.Status != "completed" || row.Reason != "USER_STOP" || row.FinalizationPending {
					t.Fatal("Stop failed to settle the admitted session", row)
				}
			}
			if h.launcher.starts.Load() != 0 || h.launcher.checks.Load() != 0 {
				t.Fatal("Stop during admission reached Chrome")
			}
		})
	}
}

func TestCaptureStopCancelsEveryPreparationPhase(t *testing.T) {
	for _, phase := range []string{"check", "proxy", "launch"} {
		t.Run(phase, func(t *testing.T) {
			entered, canceled := make(chan struct{}), make(chan struct{})
			blocked := func(ctx context.Context) {
				close(entered)
				<-ctx.Done()
				close(canceled)
			}
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				if phase == "check" {
					h.launcher.check = func(ctx context.Context) model.BrowserAvailability {
						blocked(ctx)
						return model.BrowserAvailability{Code: "CANCELED"}
					}
				}
				if phase == "launch" {
					h.launcher.start = func(ctx context.Context, _ LaunchOptions) (Process, error) { blocked(ctx); return nil, ctx.Err() }
				}
			})
			if phase == "proxy" {
				h.service.proxy = func(ctx context.Context, _ model.BrowserCaptureConfig, _ func(context.Context, *http.Request) error, _ func(model.Exchange, *url.URL) error) (*Endpoint, error) {
					blocked(ctx)
					return nil, ctx.Err()
				}
			}
			if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
				t.Fatal(err)
			}
			waitCaptureValue(t, entered)
			if _, err := h.service.Stop(context.Background(), captureID); err != nil {
				t.Fatal(err)
			}
			waitCaptureValue(t, canceled)
			row := joinCapture(t, h.service, captureID)
			if row.Status != "completed" || row.Reason != "USER_STOP" || !row.ProcessExited || !row.ProfileRemoved {
				t.Fatalf("successful Stop was not preserved after canceling %s: %+v", phase, row)
			}
		})
	}
}

func TestCaptureKeepsIndependentLaunchFailureWhenStopAlsoArrives(t *testing.T) {
	entered := make(chan struct{})
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.launcher.start = func(ctx context.Context, _ LaunchOptions) (Process, error) {
			close(entered)
			<-ctx.Done()
			return nil, fail("CHROME_LAUNCH_FAILED")
		}
	})
	if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
		t.Fatal(err)
	}
	waitCaptureValue(t, entered)
	if _, err := h.service.Stop(context.Background(), captureID); err != nil {
		t.Fatal(err)
	}
	row := joinCapture(t, h.service, captureID)
	if row.Status != "failed" || row.Reason != "CHROME_LAUNCH_FAILED" {
		t.Fatalf("Stop masked an independent launch failure: %+v", row)
	}
}

func TestCaptureFirstHTTPDuringLaunchIsAdmittedAndSaved(t *testing.T) {
	h := newCaptureHarness(t, nil)
	h.launcher.start = func(ctx context.Context, _ LaunchOptions) (Process, error) {
		callbacks := <-h.callbacks
		req := captureRequest(t, "https://target.test/api/a%2Fb?x=1&x=2")
		if err := callbacks.gate(ctx, req); err != nil {
			return nil, err
		}
		if err := callbacks.record(model.Exchange{RequestID: "first-navigation"}, req.URL); err != nil {
			return nil, err
		}
		return h.process, nil
	}
	if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
		t.Fatal(err)
	}
	row := awaitCaptureStatus(t, h.service, captureID, "running")
	if row.Stats.Requests != 1 || row.Stats.Attempted != 1 || row.Stats.Saved != 1 || row.Partial {
		t.Fatalf("initial navigation lost: %+v", row)
	}
}

func TestCaptureGateDoesNotExpandExactOriginGrants(t *testing.T) {
	h := newCaptureHarness(t, nil)
	callbacks := startCapture(t, h, captureID)
	for _, raw := range []string{"https://www.target.test/api", "https://sub.target.test/api", "http://target.test/api", "https://target.test:8443/api"} {
		expectCaptureCode(t, callbacks.gate(context.Background(), captureRequest(t, raw)), "SCOPE_DENIED")
	}
	for _, raw := range []string{"https://target.test/api", "https://TARGET.test:443/api"} {
		if err := callbacks.gate(context.Background(), captureRequest(t, raw)); err != nil {
			t.Fatal("denied exact effective origin", err)
		}
	}
	req := captureRequest(t, "https://target.test/api")
	req.Host = "other.test"
	expectCaptureCode(t, callbacks.gate(context.Background(), req), "SCOPE_DENIED")
	req = captureRequest(t, "https://target.test/api")
	req.Header.Set("Upgrade", "websocket")
	expectCaptureCode(t, callbacks.gate(context.Background(), req), "WEBSOCKET_UNSUPPORTED")
}

func TestCaptureProcessFailureAndMissingResponseRemainVisible(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-response", true: "failed-process"}[failed], func(t *testing.T) {
			h := newCaptureHarness(t, nil)
			callbacks := startCapture(t, h, captureID)
			if !failed {
				if err := callbacks.gate(context.Background(), captureRequest(t, "https://target.test/api")); err != nil {
					t.Fatal(err)
				}
			}
			var processErr error
			if failed {
				processErr = errors.New("private process failure")
			}
			h.process.exit(processErr)
			row := joinCapture(t, h.service, captureID)
			if !row.Partial || row.CompletedAt == nil {
				t.Fatalf("incomplete capture reported complete: %+v", row)
			}
			if failed && row.Status != "failed" {
				t.Fatalf("abnormal browser exit was hidden: %+v", row)
			}
			if !failed && (row.Stats.Requests != 1 || row.Stats.Attempted != 0) {
				t.Fatal("missing response accounting changed", row)
			}
		})
	}
}

func TestCaptureWriteFailureStopsSessionAndRetriesOnlySameIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		err          error
		attempts     int
	}{
		{"quota", "STORAGE_LIMIT", model.ErrStorageLimit, 1},
		{"write", "CAPTURE_WRITE_FAILED", errors.New("uncertain append acknowledgment"), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				h.store.append = func(context.Context, model.RecordingSession) error { return tc.err }
			})
			callbacks := startCapture(t, h, captureID)
			req := captureRequest(t, "https://target.test/api/a%2Fb?x=1&x=2")
			if err := callbacks.gate(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if err := callbacks.record(model.Exchange{RequestID: "accepted"}, req.URL); !errors.Is(err, tc.err) {
				t.Fatal(err)
			}
			row := joinCapture(t, h.service, captureID)
			if row.Status != "failed" || !row.Partial || row.Reason != tc.reason || row.Stats.Failed != 1 || row.Stats.InFlight != 0 || h.process.stopCalls.Load() == 0 {
				t.Fatalf("write failure was not finalized: %+v", row)
			}
			h.store.mu.Lock()
			ids := append([]string(nil), h.store.appendedIDs...)
			h.store.mu.Unlock()
			if len(ids) != tc.attempts {
				t.Fatal("unexpected retry count", ids)
			}
			for _, id := range ids {
				if id != ids[0] {
					t.Fatal("retry changed immutable identity", ids)
				}
			}
		})
	}
}

func TestCaptureCloseDeadlineDoesNotDiscardAcceptedWriter(t *testing.T) {
	entered, release := make(chan context.Context, 1), make(chan struct{})
	var releaseOnce sync.Once
	releaseWriter := func() { releaseOnce.Do(func() { close(release) }) }
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.append = func(ctx context.Context, row model.RecordingSession) error {
			entered <- ctx
			<-release
			if row.Target.Path != "/api/a%2Fb" || row.Entries[0].Request.Query != "x=1&x=2" {
				return errors.New("wire input changed")
			}
			return ctx.Err()
		}
	})
	defer releaseWriter()
	callbacks := startCapture(t, h, captureID)
	options := waitCaptureValue(t, h.launcher.options)
	req := captureRequest(t, "https://target.test/api/a%2Fb?x=1&x=2")
	if err := callbacks.gate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- callbacks.record(model.Exchange{RequestID: "accepted"}, req.URL) }()
	writeCtx := waitCaptureValue(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.service.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("Close did not respect observer deadline", err)
	}
	if !h.service.HasActiveWork() || writeCtx.Err() != nil {
		t.Fatal("deadline discarded owned writer", writeCtx.Err())
	}
	row := awaitCaptureStatus(t, h.service, captureID, "flushing")
	if row.Stats.InFlight != 1 || row.CompletedAt != nil {
		t.Fatal("writer was settled prematurely", row)
	}
	if _, err := os.Stat(options.ProfileDir); err != nil {
		t.Fatal("profile removed before drain", err)
	}
	releaseWriter()
	if err := waitCaptureValue(t, result); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	row = joinCapture(t, h.service, captureID)
	if row.Stats.Saved != 1 || row.Stats.InFlight != 0 || row.Status != "completed" || row.Partial || !row.ProfileRemoved {
		t.Fatalf("accepted write lost after shutdown: %+v", row)
	}
}

func TestCaptureRemovesProfileOnlyAfterConfirmedExit(t *testing.T) {
	for _, exited := range []bool{false, true} {
		t.Run(map[bool]string{false: "still-alive", true: "exited"}[exited], func(t *testing.T) {
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				if !exited {
					h.process.stop = func(context.Context) error { return errors.New("process did not exit") }
				}
			})
			startCapture(t, h, captureID)
			options := waitCaptureValue(t, h.launcher.options)
			if _, err := h.service.Stop(context.Background(), captureID); err != nil {
				t.Fatal(err)
			}
			row := joinCapture(t, h.service, captureID)
			_, statErr := os.Stat(options.ProfileDir)
			if row.ProcessExited != exited || row.ProfileRemoved != exited || (exited && !errors.Is(statErr, os.ErrNotExist)) || (!exited && statErr != nil) {
				t.Fatalf("unsafe profile cleanup: %+v stat=%v", row, statErr)
			}
			if !exited {
				if row.Status != "failed" || !row.Partial {
					t.Fatal("live process was hidden", row)
				}
				want := []model.TrafficActivity{{ID: captureID, Kind: "browser", Phase: "attention"}}
				if activity := h.service.Activity(); !reflect.DeepEqual(activity, want) {
					t.Fatal("unconfirmed process exit did not request attention", activity)
				}
				_, err := h.service.Start(context.Background(), captureConfig(secondCaptureID))
				expectCaptureCode(t, err, "BROWSER_CAPTURE_UNAVAILABLE")
			} else if activity := h.service.Activity(); len(activity) != 0 {
				t.Fatal("confirmed exit still reported active work", activity)
			}
		})
	}
}

func TestCaptureFinishDistinguishesChromeFailureFromOwnedStopSignal(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason string
		priorExit            bool
	}{
		{name: "already failed", status: "failed", reason: "CHROME_EXIT_FAILED", priorExit: true},
		{name: "owner terminated", status: "completed", reason: "USER_STOP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCaptureHarness(t, nil)
			cfg, err := Normalize(captureConfig(captureID))
			if err != nil {
				t.Fatal(err)
			}
			session := model.BrowserCaptureSession{BrowserCaptureConfig: cfg, BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "running"}}
			h.store.rows[captureID] = session
			_, cancel := context.WithCancel(context.Background())
			run := &captureRun{svc: h.service, id: captureID, cfg: cfg, cancelPrepare: cancel, stop: make(chan struct{}), session: session}
			if tc.priorExit {
				h.process.exit(errors.New("Chrome already exited with failure"))
			} else {
				h.process.stop = func(context.Context) error {
					h.process.exit(errors.New("terminated by owner"))
					return nil
				}
			}
			// Reproduce the branch in which the run loop wakes on Stop first.
			run.requestStop("USER_STOP")
			run.finish(nil, h.process, "", "")
			row, err := h.service.Get(context.Background(), captureID)
			if err != nil || row.Status != tc.status || row.Reason != tc.reason || !row.ProcessExited {
				t.Fatalf("wrong terminal state: %+v, error %v", row, err)
			}
		})
	}
}

func TestCaptureInterruptedIdentityNeverRelaunches(t *testing.T) {
	h := newCaptureHarness(t, nil)
	cfg, err := Normalize(captureConfig(captureID))
	if err != nil {
		t.Fatal(err)
	}
	h.store.rows[captureID] = model.BrowserCaptureSession{BrowserCaptureConfig: cfg, BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "interrupted", Partial: true, Reason: "APPLICATION_INTERRUPTED"}}
	row, err := h.service.Start(context.Background(), captureConfig(captureID))
	if err != nil || row.Status != "interrupted" || !reflect.DeepEqual(row.BrowserCaptureConfig, cfg) || h.launcher.starts.Load() != 0 || h.launcher.checks.Load() != 0 || h.store.creates.Load() != 0 {
		t.Fatal("stored launch identity was replayed", row, err)
	}
}

func TestCaptureLostStartAcknowledgmentReconcilesWithoutLaunching(t *testing.T) {
	lostAck := errors.New("starting row committed but acknowledgment lost")
	var uncertain atomic.Bool
	var boundedReadbacks atomic.Int64
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.created = func(_ context.Context, row model.BrowserCaptureSession) error {
			if row.Status != "starting" {
				return errors.New("acceptance did not store starting identity")
			}
			uncertain.Store(true)
			return lostAck
		}
		h.store.get = func(ctx context.Context, _ string) {
			if uncertain.Load() {
				if _, bounded := ctx.Deadline(); bounded {
					boundedReadbacks.Add(1)
				}
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = h.service.Start(ctx, captureConfig(captureID))
	row := joinCapture(t, h.service, captureID)
	if row.Status != "interrupted" || row.Reason != "START_ACCEPTANCE_UNCERTAIN" || !row.Partial || row.CompletedAt == nil || row.FinalizationPending {
		t.Fatalf("uncertain acceptance left a launchable identity: %+v", row)
	}
	if h.launcher.checks.Load() != 0 || h.launcher.starts.Load() != 0 || len(h.callbacks) != 0 || boundedReadbacks.Load() == 0 {
		t.Fatal("uncertain acceptance launched or skipped bounded readback")
	}
	again, err := h.service.Start(context.Background(), captureConfig(captureID))
	if err != nil || again.Status != "interrupted" || again.Reason != row.Reason || h.store.creates.Load() != 1 || h.launcher.starts.Load() != 0 {
		t.Fatal("retry re-created an uncertain command", again, err)
	}
}

func TestCaptureShutdownPreservesInterruptedAcceptance(t *testing.T) {
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.created = func(context.Context, model.BrowserCaptureSession) error {
			return errors.New("start committed but acknowledgment lost")
		}
		firstUpdate := true
		h.store.update = func(_ context.Context, id string, progress model.BrowserCaptureProgress) error {
			if firstUpdate {
				firstUpdate = false
				h.service.BeginShutdown()
				return errors.New("terminal write failed")
			}
			h.store.saveProgress(id, progress)
			return nil
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = h.service.Start(ctx, captureConfig(captureID))
	if err := h.service.Close(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := h.store.Get(ctx, captureID)
	if err != nil || row == nil || row.Status != "interrupted" || row.Reason != "START_ACCEPTANCE_UNCERTAIN" || row.CompletedAt == nil || h.launcher.starts.Load() != 0 {
		t.Fatalf("shutdown changed the interrupted receipt: %+v, %v", row, err)
	}
}

func TestCaptureLostTerminalAcknowledgmentReadsBackExactProgress(t *testing.T) {
	for _, terminal := range []string{"completed", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			var terminalCommitted atomic.Bool
			var boundedReadbacks atomic.Int64
			var expected model.BrowserCaptureProgress
			var duringSave []model.TrafficActivity
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				h.store.update = func(_ context.Context, id string, progress model.BrowserCaptureProgress) error {
					if terminalCommitted.Load() {
						return errors.New("stored terminal row rejects further transitions")
					}
					h.store.saveProgress(id, progress)
					if progress.Status == terminal {
						expected = progress
						duringSave = h.service.Activity()
						terminalCommitted.Store(true)
						return errors.New("terminal row committed but acknowledgment lost")
					}
					return nil
				}
				h.store.get = func(ctx context.Context, _ string) {
					if terminalCommitted.Load() {
						if _, bounded := ctx.Deadline(); bounded {
							boundedReadbacks.Add(1)
						}
					}
				}
			})
			startCapture(t, h, captureID)
			if terminal == "failed" {
				h.process.exit(errors.New("abnormal process exit"))
			} else if _, err := h.service.Stop(context.Background(), captureID); err != nil {
				t.Fatal(err)
			}
			row := joinCapture(t, h.service, captureID)
			if !terminalCommitted.Load() || boundedReadbacks.Load() == 0 || !reflect.DeepEqual(row.BrowserCaptureProgress, expected) || row.FinalizationPending {
				t.Fatalf("committed terminal progress was reported uncertain: %+v", row)
			}
			if !reflect.DeepEqual(duringSave, []model.TrafficActivity{{ID: captureID, Kind: "browser", Phase: "saving"}}) || len(h.service.Activity()) != 0 {
				t.Fatalf("terminal write was not distinguished from completed activity: %+v", duringSave)
			}
			if err := h.service.Close(context.Background()); err != nil {
				t.Fatal("exact committed final state was not acknowledged", err)
			}
		})
	}
}

func TestCaptureGateBlocksLocalControlPortsBeforeRequestAdmission(t *testing.T) {
	h := newCaptureHarness(t, func(_ *captureHarness, opts *Options) { opts.ForbiddenPorts = []int{80, 8443} })
	cfg := captureConfig(captureID)
	cfg.AllowedOrigins = []string{
		"http://localhost", "http://127.0.0.1:8443", "http://127.1.2.3:8443", "https://[::1]:8443", "http://[::ffff:127.0.0.1]:8443",
		"http://127.0.0.1:8444", "http://remote.test:8443",
	}
	if _, err := h.service.Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	callbacks := waitCaptureValue(t, h.callbacks)
	awaitCaptureStatus(t, h.service, captureID, "running")
	for _, raw := range []string{"http://LOCALHOST/api", "http://127.0.0.1:8443/api", "http://127.1.2.3:8443/api", "https://[::1]:8443/api", "http://[::ffff:127.0.0.1]:8443/api"} {
		t.Run(raw, func(t *testing.T) {
			expectCaptureCode(t, callbacks.gate(context.Background(), captureRequest(t, raw)), "SCOPE_DENIED")
		})
	}
	row, err := h.service.Get(context.Background(), captureID)
	if err != nil || row.Stats.Requests != 0 || row.Stats.Blocked != 5 {
		t.Fatal("control traffic consumed forward admission", row, err)
	}
	for _, raw := range []string{"http://127.0.0.1:8444/api", "http://remote.test:8443/api"} {
		if err := callbacks.gate(context.Background(), captureRequest(t, raw)); err != nil {
			t.Fatal("unrelated explicit grant was blocked", err)
		}
	}
}

func TestCaptureUnresolvedAcceptancePreservesPendingIdentity(t *testing.T) {
	for _, lookupFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "uncertain-create-missing-row", true: "committed-create-unavailable-readback"}[lookupFails], func(t *testing.T) {
			var uncertain atomic.Bool
			lostAck := errors.New("start acceptance result unknown")
			h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
				h.closeCode = "SESSION_FINALIZATION_FAILED"
				if lookupFails {
					h.store.created = func(context.Context, model.BrowserCaptureSession) error {
						uncertain.Store(true)
						return lostAck
					}
					h.store.getError = func(_ context.Context, id string) error {
						if id == captureID && uncertain.Load() {
							return errors.New("acceptance readback unavailable")
						}
						return nil
					}
				} else {
					h.store.create = func(context.Context) error { return lostAck }
				}
			})
			_, _ = h.service.Start(context.Background(), captureConfig(captureID))
			pending := joinCapture(t, h.service, captureID)
			if pending.Status != "interrupted" || pending.Reason != "START_ACCEPTANCE_UNCERTAIN" || !pending.Partial || !pending.FinalizationPending || !h.service.HasActiveWork() {
				t.Fatalf("unresolved acceptance disappeared: %+v", pending)
			}
			if got := h.service.Activity(); !reflect.DeepEqual(got, []model.TrafficActivity{{ID: captureID, Kind: "browser", Phase: "attention"}}) {
				t.Fatalf("unresolved terminal capture did not request attention: %+v", got)
			}
			if availability := h.service.Availability(context.Background()); availability.Available || availability.Code != "BROWSER_CAPTURE_UNAVAILABLE" {
				t.Fatal("unresolved acceptance advertised another launch", availability)
			}
			_, err := h.service.Start(context.Background(), captureConfig(secondCaptureID))
			expectCaptureCode(t, err, "BROWSER_CAPTURE_UNAVAILABLE")
			again, err := h.service.Start(context.Background(), captureConfig(captureID))
			if err != nil || !reflect.DeepEqual(pending, again) {
				t.Fatal("same identity lost its pending view", again, err)
			}
			stillPending, err := h.service.Get(context.Background(), captureID)
			if err != nil || !reflect.DeepEqual(pending, stillPending) || h.launcher.starts.Load() != 0 || h.launcher.checks.Load() != 0 || h.store.creates.Load() != 1 || len(h.callbacks) != 0 {
				t.Fatal("new command discarded pending state or launched", stillPending, err)
			}
			expectCaptureCode(t, h.service.Close(context.Background()), "SESSION_FINALIZATION_FAILED")
		})
	}
}

func TestCaptureKnownQuotaRollbackDoesNotLatchUncertainty(t *testing.T) {
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.create = func(context.Context) error {
			if h.store.creates.Load() == 1 {
				return model.ErrStorageLimit
			}
			return nil
		}
	})
	_, err := h.service.Start(context.Background(), captureConfig(captureID))
	if !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("known quota rejection changed", err)
	}
	deadline := time.After(2 * time.Second)
	for h.service.HasActiveWork() {
		select {
		case <-deadline:
			t.Fatal("known rollback left a pending launch")
		case <-time.After(time.Millisecond):
		}
	}
	if availability := h.service.Availability(context.Background()); !availability.Available {
		t.Fatal("known rollback disabled capture", availability)
	}
	startCapture(t, h, secondCaptureID)
	if h.launcher.starts.Load() != 1 {
		t.Fatal("rejected command affected the next launch")
	}
}

func TestCaptureBlockedOriginContainsNoPathOrQuery(t *testing.T) {
	h := newCaptureHarness(t, nil)
	callbacks := startCapture(t, h, captureID)
	req := captureRequest(t, "https://LOGIN.IDP.test:443/authorize?state=PRIVATE_STATE&code=PRIVATE_CODE#PRIVATE_FRAGMENT")
	expectCaptureCode(t, callbacks.gate(context.Background(), req), "SCOPE_DENIED")
	row, err := h.service.Get(context.Background(), captureID)
	if err != nil || row.LastBlockedOrigin != "https://login.idp.test:443" || row.LastBlockedReason != "SCOPE_DENIED" || row.Stats.Blocked != 1 || row.Stats.Requests != 0 {
		t.Fatal("blocked origin was absent, sensitive or granted", row, err)
	}
}
