package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"ffuuzz/internal/model"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func (r *run) browse() error {
	if err := r.browser.Check(r.ctx); err != nil {
		return err
	}
	profile, err := os.MkdirTemp("", "ffuuzz-crawl-chrome-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(profile); err != nil {
			r.svc.logger.Warn().Err(err).Str("crawl_id", r.job.ID).Msg("crawl browser profile cleanup failed")
		}
	}()
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(r.browser.Executable), chromedp.UserDataDir(profile), chromedp.ProxyServer(r.endpoint.URL), chromedp.UserAgent(r.cfg.UserAgent),
		chromedp.Flag("proxy-bypass-list", "<-loopback>"), chromedp.Flag("disable-quic", true),
		chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"), chromedp.Flag("disable-background-networking", true), chromedp.Flag("disable-sync", true))
	if len(r.endpoint.BrowserSPKI) > 0 {
		// The isolated browser accepts only the proxy keys for scoped HTTPS hosts.
		opts = append(opts, chromedp.Flag("ignore-certificate-errors-spki-list", strings.Join(r.endpoint.BrowserSPKI, ",")))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(r.ctx, opts...)
	defer cancelAlloc()
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()
	if err := chromedp.Run(browserCtx, network.Enable()); err != nil {
		return err
	}
	// The HTTP login ran through the same proxy and jar; transfer cookies into
	// this new browser profile rather than requiring manual browser login.
	if err := r.transferCookies(browserCtx); err != nil {
		return err
	}
	// Keep browser-managed cookies and storage in the same isolated context.
	if err := r.browserSetup(browserCtx); err != nil {
		return err
	}
	queue := []page{{r.cfg.TargetURL, 0}}
	target, _ := url.Parse(r.cfg.TargetURL)
	seen := map[string]bool{crawlURLKey(target, true): true}
	r.update(func(j *model.CrawlJob) { j.Stats.Discovered++ })
	for len(queue) > 0 {
		// Persist at most once per page; cancellation stops progress writes too.
		if err := r.persistProgress(); err != nil {
			return err
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if r.limitReached.Load() {
			return nil
		}
		current := queue[0]
		queue = queue[1:]
		// Navigation may wait for several resources in the shared RPS queue.
		// Each forwarded request has its own timeout after that queue; navigation
		// remains bounded by the overall job context rather than consuming it twice.
		callCtx, cancel := context.WithCancel(browserCtx)
		var snapshot browserSnapshot
		err := r.navigateBrowser(callCtx, current.url)
		if err == nil && r.cfg.BrowserReadySelector != "" {
			err = r.browserWaitVisible(callCtx, r.cfg.BrowserReadySelector)
		}
		if err == nil {
			err = chromedp.Run(callCtx, chromedp.Sleep(time.Duration(r.cfg.BrowserWaitMS)*time.Millisecond))
		}
		if err == nil && current.depth < *r.cfg.MaxDepth {
			snapshot, err = readBrowserSnapshot(callCtx, r.cfg.MaxBodyBytes)
		}
		cancel()
		if err != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			r.update(func(j *model.CrawlJob) {
				j.Stats.Errors++
				j.Partial = true
				j.Messages = appendBounded(j.Messages, "browser navigation failed")
			})
			continue
		}
		r.update(func(j *model.CrawlJob) { j.Stats.Visited++ })
		if current.depth >= *r.cfg.MaxDepth {
			continue
		}
		u, err := url.Parse(snapshot.Location)
		if err != nil || !inScope(r.cfg, u) {
			continue
		}
		if snapshot.Truncated {
			r.update(func(j *model.CrawlJob) { j.Partial = true })
		}
		for v := range extractLinks(u, []byte(snapshot.Source), false, r.markLinkLimit) {
			if err := r.ctx.Err(); err != nil {
				return err
			}
			if !inScope(r.cfg, v) {
				continue
			}
			key := crawlURLKey(v, true)
			if seen[key] {
				continue
			}
			if len(seen) >= r.cfg.MaxRequests*4 {
				r.update(func(j *model.CrawlJob) { j.Partial = true })
				break
			}
			seen[key] = true
			queue = append(queue, page{v.String(), current.depth + 1})
			r.update(func(j *model.CrawlJob) { j.Stats.Discovered++ })
		}
	}
	return nil
}

type browserSnapshot struct {
	Location  string `json:"location"`
	Source    string `json:"source"`
	Truncated bool   `json:"truncated"`
}

func readBrowserSnapshot(ctx context.Context, maxBytes int) (browserSnapshot, error) {
	var snapshot browserSnapshot
	inWorld, err := browserMainWorld(ctx)
	if err != nil {
		return snapshot, err
	}
	// Limit UTF-8 bytes before returning HTML over CDP, without splitting a character.
	err = chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(() => {
		const html = document.documentElement?.outerHTML ?? '';
		const bytes = new Uint8Array(Math.min(%d, html.length * 3));
		const {read, written} = new TextEncoder().encodeInto(html, bytes);
		return {location: location.href, source: new TextDecoder().decode(bytes.subarray(0, written)), truncated: read < html.length};
	})()`, maxBytes), &snapshot, inWorld))
	return snapshot, err
}

// Import only final accepted identities, retaining path and security attributes.
func (r *run) transferCookies(ctx context.Context) error {
	jar, ok := r.client.Jar.(*crawlCookieJar)
	if !ok {
		return fmt.Errorf("crawl cookie metadata unavailable")
	}
	for _, entry := range jar.snapshot() {
		cookie := entry.Cookie
		params := network.SetCookie(cookie.Name, cookie.Value).WithURL(entry.URL).WithPath(cookie.Path).WithSecure(cookie.Secure).WithHTTPOnly(cookie.HttpOnly)
		if cookie.Domain != "" {
			params = params.WithDomain(cookie.Domain)
		}
		if !cookie.Expires.IsZero() {
			expires := cdp.TimeSinceEpoch(cookie.Expires)
			params = params.WithExpires(&expires)
		}
		switch cookie.SameSite {
		case http.SameSiteLaxMode:
			params = params.WithSameSite(network.CookieSameSiteLax)
		case http.SameSiteStrictMode:
			params = params.WithSameSite(network.CookieSameSiteStrict)
		case http.SameSiteNoneMode:
			params = params.WithSameSite(network.CookieSameSiteNone)
		}
		if err := chromedp.Run(ctx, params); err != nil {
			return fmt.Errorf("browser cookie transfer failed")
		}
	}
	return nil
}
