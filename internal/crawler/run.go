package crawler

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"ffuuzz/internal/browserinstall"
	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/temoto/robotstxt"
)

type run struct {
	mu               sync.Mutex
	persistMu        sync.Mutex // Orders snapshots without blocking in-memory status reads.
	gateMu           sync.Mutex
	recordSlots      chan struct{}
	forwardPacer     *traffic.Limiter
	svc              *Service
	cfg              model.CrawlConfig
	job              model.CrawlJob
	ctx              context.Context
	cancel           context.CancelFunc
	client           *http.Client
	endpoint         *ProxyEndpoint
	browser          browserinstall.Installation
	nextRequest      time.Time
	robots           map[string]*robotstxt.Group // Built before login/HTML/browser traversal.
	prefix           []model.Exchange
	login            atomic.Bool
	loadingRobots    atomic.Bool
	limitReached     atomic.Bool
	targetNavigation atomic.Bool
}

func (r *run) execute() {
	defer r.cancel()
	r.change(func(j *model.CrawlJob) {
		if j.Status == model.CrawlQueued {
			j.Status = model.CrawlRunning
		}
	})
	err := r.start()
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		r.svc.logger.Error().Err(err).Str("crawl_id", r.job.ID).Msg("crawl execution failed")
	}
	r.cancel()
	var closeErr error
	if r.endpoint != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		closeErr = r.endpoint.Close(ctx)
		cancel()
		if closeErr != nil {
			r.svc.logger.Error().Err(closeErr).Str("crawl_id", r.job.ID).Msg("crawl proxy cleanup failed")
		}
	}
	// Final status is written under the recorder lock after synchronous captures
	// drain, keeping the terminal snapshot consistent with the recording IDs.
	_ = r.lockRecords(context.Background())
	r.change(func(j *model.CrawlJob) {
		now := time.Now().UTC()
		j.CompletedAt = &now
		switch {
		case j.Status == model.CrawlFailed:
			j.Partial = true
		case errors.Is(err, context.Canceled):
			j.Status = model.CrawlStopped
			j.Partial = true
		case errors.Is(err, context.DeadlineExceeded):
			j.Status = model.CrawlFinished
			j.Partial = true
			j.Messages = append(j.Messages, "crawl duration limit reached")
		case errors.Is(err, ErrRequestLimit):
			j.Status = model.CrawlFinished
			j.Partial = true
		case err != nil:
			j.Status = model.CrawlFailed
			j.Partial = true
			j.Messages = append(j.Messages, safeError(err))
		case closeErr != nil:
			j.Status = model.CrawlFailed
		default:
			j.Status = model.CrawlFinished
		}
		if closeErr != nil {
			j.Partial = true
			message := "crawl proxy cleanup failed"
			if errors.Is(closeErr, context.DeadlineExceeded) {
				message = "crawl proxy cleanup timed out"
			}
			j.Messages = appendBounded(j.Messages, message)
		}
		if r.limitReached.Load() {
			j.Partial = true
			j.Messages = append(j.Messages, "crawl request limit reached")
		}
	})
	r.unlockRecords()
	r.svc.mu.Lock()
	delete(r.svc.active, r.job.ID)
	r.svc.mu.Unlock()
}

func (r *run) start() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.svc.proxy == nil {
		return fmt.Errorf("crawl proxy not configured")
	}
	endpoint, err := r.svc.proxy(r.ctx, r.cfg, r.gate, r.record)
	if err != nil {
		return err
	}
	r.endpoint = endpoint
	proxyURL, err := url.Parse(endpoint.URL)
	if err != nil {
		return err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(proxyURL)
	tr.TLSClientConfig = endpoint.TLSConfig
	tr.DisableCompression = false
	defer tr.CloseIdleConnections()
	jar := newCrawlCookieJar()
	// The proxy starts RequestTimeoutMS after the shared RPS gate. This client
	// follows the job context so queue time cannot cause false request timeouts.
	r.client = &http.Client{Transport: tr, Jar: jar, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	target, _ := url.Parse(r.cfg.TargetURL)
	for name, value := range r.cfg.Cookies {
		jar.SetCookies(target, []*http.Cookie{{Name: name, Value: value, Path: "/", Secure: target.Scheme == "https"}})
	}
	if *r.cfg.RespectRobots {
		// Load policy before starting any login, discovery or browser traffic.
		r.loadingRobots.Store(true)
		if err := r.loadRobots(); err != nil {
			return err
		}
		r.loadingRobots.Store(false)
	}
	r.login.Store(true)
	for _, step := range r.cfg.Login {
		body, _ := base64.StdEncoding.DecodeString(step.BodyB64)
		resp, _, err := r.fetch(step.Method, step.URL, step.Headers, body)
		if err != nil {
			return fmt.Errorf("login request failed: %w", err)
		}
		if (step.ExpectStatus != 0 && resp.StatusCode != step.ExpectStatus) || (step.ExpectStatus == 0 && (resp.StatusCode < 200 || resp.StatusCode >= 400)) {
			return fmt.Errorf("login returned status %d", resp.StatusCode)
		}
	}
	r.login.Store(false)
	if r.cfg.Mode == "browser" {
		return r.browse()
	}
	return r.crawlHTTP()
}

// Update counters without coupling each discovered link to a database write.
func (r *run) update(fn func(*model.CrawlJob)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.job)
	r.job.UpdatedAt = time.Now().UTC()
}

// Important lifecycle changes persist immediately; page progress is batched separately.
func (r *run) change(fn func(*model.CrawlJob)) {
	r.update(fn)
	_ = r.persistProgress()
}

func (r *run) persistProgress() error {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	r.mu.Lock()
	snapshot := cloneJob(r.job)
	r.mu.Unlock()
	// Final acknowledgement has its own lifetime after cancellation of target traffic.
	if snapshot.CompletedAt != nil {
		return completion.Retry(r.svc.completionCtx, func(ctx context.Context) error {
			return r.svc.jobs.Update(ctx, snapshot)
		}, func(err error) {
			r.svc.logger.Error().Err(err).Str("crawl_id", snapshot.ID).Msg("crawl completion persistence failed")
		})
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.svc.jobs.Update(ctx, snapshot); err != nil {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		r.svc.logger.Error().Err(err).Str("crawl_id", snapshot.ID).Msg("crawl status persistence failed")
		r.update(func(j *model.CrawlJob) {
			j.Partial = true
			j.Status = model.CrawlFailed
			j.Messages = appendBounded(j.Messages, "crawl status persistence failed")
		})
		r.cancel()
		return err
	}
	return nil
}

func cloneJob(j model.CrawlJob) model.CrawlJob {
	j.RecordingIDs = append([]string{}, j.RecordingIDs...)
	j.Messages = append([]string(nil), j.Messages...)
	if j.CompletedAt != nil {
		t := *j.CompletedAt
		j.CompletedAt = &t
	}
	return j
}

func appendBounded(messages []string, message string) []string {
	if len(messages) < 50 {
		return append(messages, message)
	}
	return messages
}
