package browsercapture

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Authorization sees upgrades before hop-by-hop stripping and applies to every hop.
func (r *captureRun) gate(ctx context.Context, req *http.Request) error {
	select {
	case <-r.stop:
		return fail("BROWSER_CAPTURE_STOPPING")
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if req == nil || req.URL == nil {
		return r.blocked("SCOPE_DENIED")
	}
	origin, err := Origin(req.URL)
	if err != nil {
		return r.blocked("SCOPE_DENIED")
	}
	allowed := false
	for _, o := range r.cfg.AllowedOrigins {
		allowed = allowed || origin == o
	}
	if !allowed {
		return r.blockedAt("SCOPE_DENIED", origin)
	}
	// The proxy dialer also checks resolved addresses, covering local DNS aliases.
	ip, ipErr := netip.ParseAddr(req.URL.Hostname())
	if strings.EqualFold(req.URL.Hostname(), "localhost") || ipErr == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsUnspecified()) {
		parsed, _ := url.Parse(origin)
		port, _ := strconv.Atoi(parsed.Port())
		for _, protected := range r.svc.opts.ForbiddenPorts {
			if port == protected {
				return r.blockedAt("SCOPE_DENIED", origin)
			}
		}
	}
	if req.Host != "" {
		hostURL, err := url.Parse(req.URL.Scheme + "://" + req.Host)
		if err != nil {
			return r.blockedAt("SCOPE_DENIED", origin)
		}
		h, err := Origin(hostURL)
		if err != nil || h != origin {
			return r.blockedAt("SCOPE_DENIED", origin)
		}
	}
	if req.Header.Get("Upgrade") != "" {
		return r.blockedAt("WEBSOCKET_UNSUPPORTED", origin)
	}
	if req.Method == http.MethodConnect {
		return nil
	}
	r.mu.Lock()
	if r.session.Status != "running" && (r.session.Status != "starting" || !r.launching) {
		r.mu.Unlock()
		return fail("BROWSER_CAPTURE_STOPPING")
	}
	if r.session.Stats.Requests >= r.svc.opts.MaxRequests {
		r.mu.Unlock()
		r.requestStop("REQUEST_LIMIT")
		return fail("REQUEST_LIMIT")
	}
	r.session.Stats.Requests++
	r.session.UpdatedAt = time.Now().UTC()
	r.mu.Unlock()
	return nil
}
