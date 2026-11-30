package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

func (r *run) gate(ctx context.Context, req *http.Request) error {
	policyRead := r.isRobotsPolicyRead(req.Method, req.URL)
	if !inScope(r.cfg, req.URL) && !policyRead {
		r.update(func(j *model.CrawlJob) { j.Stats.Skipped++ })
		return fmt.Errorf("URL outside crawl scope")
	}
	allowed := r.login.Load()
	for _, method := range r.cfg.AllowedMethods {
		if req.Method == method {
			allowed = true
		}
	}
	if !allowed {
		r.update(func(j *model.CrawlJob) { j.Stats.Skipped++ })
		return fmt.Errorf("method outside allowed_methods")
	}
	if group := r.robots[origin(req.URL)]; !policyRead && group != nil && !group.Test(req.URL.EscapedPath()+querySuffix(req.URL)) {
		r.update(func(j *model.CrawlJob) { j.Stats.Skipped++ })
		return fmt.Errorf("robots.txt excludes URL")
	}
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	if err := r.ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	count := r.job.Stats.Requests
	r.mu.Unlock()
	if count >= r.cfg.MaxRequests {
		r.limitReached.Store(true)
		return ErrRequestLimit
	}
	if wait := time.Until(r.nextRequest); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		}
	}
	interval := time.Duration(float64(time.Second) / r.cfg.RPS)
	if group := r.robots[origin(req.URL)]; group != nil && group.CrawlDelay > interval {
		interval = group.CrawlDelay
	}
	if r.forwardPacer == nil {
		r.forwardPacer = traffic.NewLimiter(0)
	}
	forwardCtx := traffic.WithPacing(req.Context(), r.forwardPacer, interval)
	if policyRead {
		forwardCtx = context.WithValue(forwardCtx, robotsPolicyReadKey{}, true)
	}
	primary := isPrimaryOrigin(r.cfg, req)
	if !primary && browserDirectNavigation(req) {
		// A cross-origin hop cannot regain credentials by redirecting back.
		r.targetNavigation.Store(false)
	}
	trusted := primary && !policyRead && r.allowRequestCredentials(req)
	*req = *req.WithContext(context.WithValue(forwardCtx, sessionPolicyKey{}, sessionPolicy{
		trusted: trusted, primary: primary, sandbox: SandboxAuxiliaryResponse(r.cfg, req),
	}))
	if trusted {
		for k, vv := range r.cfg.Headers {
			if _, exists := req.Header[http.CanonicalHeaderKey(k)]; !exists {
				req.Header[k] = append([]string(nil), vv...)
			}
		}
	} else {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
	}
	// Delay applies across every proxy connection and counts each upstream hop.
	r.update(func(j *model.CrawlJob) { j.Stats.Requests++ })
	r.nextRequest = time.Now().Add(interval)
	return r.ctx.Err()
}

// Browser metadata keeps auxiliary pages from borrowing the target's credentials.
func (r *run) allowRequestCredentials(req *http.Request) bool {
	if r.cfg.Mode != "browser" || r.login.Load() {
		return true
	}
	site := req.Header.Values("Sec-Fetch-Site")
	if len(site) == 0 {
		// Cleartext, single-origin jobs may run without Fetch Metadata.
		source := req.Header.Get("Origin")
		return len(r.cfg.ScopeOrigins) == 1 && (source == "" || source == r.cfg.ScopeOrigins[0])
	}
	return len(site) == 1 && (site[0] == "same-origin" || (r.targetNavigation.Load() && browserDirectNavigation(req)))
}

func browserDirectNavigation(req *http.Request) bool {
	return req.Header.Get("Sec-Fetch-Site") == "none" &&
		req.Header.Get("Sec-Fetch-Mode") == "navigate" && req.Header.Get("Sec-Fetch-Dest") == "document"
}

func (r *run) isRobotsPolicyRead(method string, u *url.URL) bool {
	return r.loadingRobots.Load() && method == http.MethodGet && isRobotsURL(r.cfg, u)
}

const robotsPolicyMaxBytes = 1 << 20

type robotsPolicyReadKey struct{}

// ResponseBodyLimit keeps robots policy complete even with a small page budget.
// Only the gate can grant the policy budget to a proxied request.
func ResponseBodyLimit(cfg model.CrawlConfig, req *http.Request) int {
	if policyRead, _ := req.Context().Value(robotsPolicyReadKey{}).(bool); policyRead {
		return robotsPolicyMaxBytes
	}
	return cfg.MaxBodyBytes
}

func isPrimaryOrigin(cfg model.CrawlConfig, req *http.Request) bool {
	return len(cfg.ScopeOrigins) > 0 && origin(req.URL) == cfg.ScopeOrigins[0]
}

func isRobotsURL(cfg model.CrawlConfig, u *url.URL) bool {
	if cfg.RespectRobots == nil || !*cfg.RespectRobots || u == nil || u.User != nil || u.Path != "/robots.txt" || u.RawQuery != "" || u.ForceQuery {
		return false
	}
	for _, o := range cfg.ScopeOrigins {
		if origin(u) == o {
			return true
		}
	}
	return false
}
