package crawler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
	"github.com/temoto/robotstxt"
)

type captureStoreFunc func(context.Context, string, model.RecordingSession) (string, error)

func (f captureStoreFunc) AppendCrawlSession(ctx context.Context, id string, s model.RecordingSession) (string, error) {
	return f(ctx, id, s)
}

func captureRun(t *testing.T, store RecordingStore) *run {
	t.Helper()
	cfg, err := Normalize(model.CrawlConfig{TargetURL: "http://target.test/", RPS: 5, MaxRequests: 3})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := New(&lifecycleJobs{rows: make(map[string]model.CrawlJob)}, store, nil, "", zerolog.Nop())
	t.Cleanup(func() { cancel(); s.cancelCompletion() })
	return &run{svc: s, ctx: ctx, cancel: cancel, cfg: cfg, job: model.CrawlJob{ID: "capture", Status: model.CrawlRunning}}
}

func TestCrawlCaptureWaitSharesStorageAndCompletionBudgets(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "capture_budget", true: "completion_budget"}[shutdown], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered := make(chan context.Context, 2)
				release := make(chan struct{})
				var calls atomic.Int32
				r := captureRun(t, captureStoreFunc(func(ctx context.Context, _ string, _ model.RecordingSession) (string, error) {
					calls.Add(1)
					entered <- ctx
					<-release
					return "", ctx.Err()
				}))
				u, _ := url.Parse(r.cfg.TargetURL)
				first := make(chan error, 1)
				go func() { first <- r.record(model.Exchange{RequestID: "first"}, u) }()
				activeCtx := <-entered
				var closed chan error
				if shutdown {
					r.svc.active[r.job.ID] = r
					r.svc.wg.Add(1)
					closed = make(chan error, 1)
					go func() { closed <- r.svc.Close(context.Background()) }()
					synctest.Wait()
				}
				time.Sleep(3 * time.Second)
				queued := make(chan error, 1)
				go func() { queued <- r.record(model.Exchange{RequestID: "queued"}, u) }()
				synctest.Wait()
				wait := 5 * time.Second
				if shutdown {
					wait = 2 * time.Second
				}
				time.Sleep(wait)
				synctest.Wait()
				select {
				case err := <-queued:
					if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
						t.Error("queued capture ignored its boundary", err)
					}
				default:
					t.Error("record lock outlived the capture boundary")
				}
				if activeCtx.Err() == nil || calls.Load() != 1 {
					t.Error("expired capture reached storage", activeCtx.Err(), calls.Load())
				}
				close(release)
				if err := <-first; !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
					t.Error("active capture lost its completion boundary", err)
				}
				if shutdown {
					r.svc.wg.Done()
					if err := <-closed; !errors.Is(err, context.DeadlineExceeded) {
						t.Error("shutdown lost the completion deadline", err)
					}
				}
			})
		})
	}
}

func TestCrawlAcceptedCaptureSurvivesExecutionCancellation(t *testing.T) {
	var calls int
	r := captureRun(t, captureStoreFunc(func(ctx context.Context, _ string, s model.RecordingSession) (string, error) {
		calls++
		if ctx.Err() != nil || s.Entries[0].Request.Path != "/a%2Fb" {
			t.Error("accepted response lost its completion context or wire path")
		}
		return "saved", nil
	}))
	u, _ := url.Parse(r.cfg.TargetURL + "a%2Fb?")
	r.cancel()
	if err := r.record(model.Exchange{RequestID: "accepted"}, u); err != nil || r.job.Stats.Recorded != 1 {
		t.Fatal("execution cancellation dropped an accepted response", err)
	}
	r.svc.cancelCompletion()
	if err := r.record(model.Exchange{RequestID: "late"}, u); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("late response restarted the storage budget", err, calls)
	}
}

func TestCrawlPacingSurvivesGlobalQueue(t *testing.T) {
	for _, delay := range []time.Duration{0, 350 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := captureRun(t, nil)
				r.cfg.Headers = http.Header{"X-Crawl": {"kept"}}
				if delay > 0 {
					r.robots = map[string]*robotstxt.Group{"http://target.test": {CrawlDelay: delay}}
				}
				c := traffic.New(3, 1000)
				defer func() { _ = c.Close(context.Background()) }()
				var releases []func()
				for range 3 {
					release, err := c.Enter(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					releases = append(releases, release)
				}
				starts := make(chan time.Time, 3)
				for range 3 {
					req, _ := http.NewRequestWithContext(r.ctx, http.MethodGet, r.cfg.TargetURL, nil)
					if err := r.gate(req.Context(), req); err != nil || req.Header.Get("X-Crawl") != "kept" {
						t.Fatal("gate lost headers or admission", err)
					}
					go func() {
						release, err := c.Acquire(req.Context())
						if err != nil {
							t.Error(err)
							return
						}
						starts <- time.Now()
						release()
					}()
				}
				time.Sleep(time.Second)
				for _, release := range releases {
					release()
				}
				previous := <-starts
				for range 2 {
					current := <-starts
					if gap := current.Sub(previous); gap < max(200*time.Millisecond, delay) {
						t.Errorf("global queue emitted a local burst: gap=%s delay=%s", gap, delay)
					}
					previous = current
				}
				req, _ := http.NewRequestWithContext(r.ctx, http.MethodGet, r.cfg.TargetURL, nil)
				if err := r.gate(req.Context(), req); !errors.Is(err, ErrRequestLimit) || r.job.Stats.Requests != 3 {
					t.Fatal("pacing changed MaxRequests", err, r.job.Stats.Requests)
				}
			})
		})
	}
}
