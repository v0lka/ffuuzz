package crawler

import (
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"ffuuzz/internal/model"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Browser cookies are scoped to a host or domain, independently of origin port.
func cookieSite(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.String()
	}
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return site
	}
	return host
}

// Sandbox auxiliary documents that could share the primary browser cookie jar.
func SandboxAuxiliaryResponse(cfg model.CrawlConfig, req *http.Request) bool {
	if cfg.Mode != "browser" || isPrimaryOrigin(cfg, req) {
		return false
	}
	target, err := url.Parse(cfg.TargetURL)
	return err == nil && cookieSite(target.Hostname()) == cookieSite(req.URL.Hostname())
}

type sessionPolicyKey struct{}
type sessionPolicy struct{ trusted, primary, sandbox bool }

// Apply the gate's session decision to the client headers, leaving evidence intact.
func RewriteResponseHeaders(req *http.Request, headers http.Header) {
	policy, ok := req.Context().Value(sessionPolicyKey{}).(sessionPolicy)
	if !ok || policy.trusted {
		return
	}
	headers.Del("Set-Cookie")
	if policy.primary || policy.sandbox {
		headers.Del("Clear-Site-Data")
	}
	if policy.sandbox {
		headers.Add("Content-Security-Policy", "sandbox allow-scripts allow-forms")
	}
}

type browserCookie struct {
	Cookie http.Cookie
	URL    string
	order  uint64
}

// The standard jar hides attributes in Cookies. Retain accepted attributes by
// storage identity so browser transfer cannot resurrect a deleted path variant.
type crawlCookieJar struct {
	jar     *cookiejar.Jar
	mu      sync.Mutex
	entries map[string]browserCookie
	next    uint64
}

func newCrawlCookieJar() *crawlCookieJar {
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &crawlCookieJar{jar: jar, entries: make(map[string]browserCookie)}
}

func (j *crawlCookieJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.purgeExpired(time.Now())
	return j.jar.Cookies(u)
}

func (j *crawlCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.purgeExpired(time.Now())
	j.jar.SetCookies(u, cookies)
	if u.Scheme != "http" && u.Scheme != "https" {
		return
	}
	for _, cookie := range cookies {
		c := *cookie
		// Match RFC default-path semantics without cleaning escaped or dot segments.
		if !strings.HasPrefix(c.Path, "/") {
			c.Path = "/"
			if i := strings.LastIndex(u.Path, "/"); i > 0 {
				c.Path = u.Path[:i]
			}
		}
		// Validate each domain independently: another live cookie with the same
		// name/value must not make an invalid Set-Cookie appear accepted.
		probe, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
		candidate := c
		candidate.MaxAge, candidate.Expires = 0, time.Time{}
		probe.SetCookies(u, []*http.Cookie{&candidate})
		probeURL := *u
		probeURL.Scheme, probeURL.Path, probeURL.RawPath = "https", c.Path, ""
		if len(probe.Cookies(&probeURL)) == 0 {
			continue
		}
		domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if domain == "" {
			domain = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
			if ascii, err := idna.Lookup.ToASCII(domain); err == nil {
				domain = ascii
			}
		}
		// Host-only and explicit same-host cookies replace the same storage key.
		key := domain + "\x00" + c.Path + "\x00" + c.Name
		now := time.Now()
		if c.MaxAge < 0 || (c.MaxAge == 0 && !c.Expires.IsZero() && !c.Expires.After(now)) {
			delete(j.entries, key)
			continue
		}
		if c.MaxAge > 0 {
			c.Expires = now.Add(time.Duration(c.MaxAge) * time.Second)
		}
		source := *u
		source.Path, source.RawPath, source.RawQuery, source.Fragment = c.Path, "", "", ""
		// Replacement retains creation order, including equal-path domain variants.
		order := j.entries[key].order
		if order == 0 {
			j.next++
			order = j.next
		}
		j.entries[key] = browserCookie{Cookie: c, URL: source.String(), order: order}
	}
}

// Snapshot returns final live identities rather than replaying raw response history.
func (j *crawlCookieJar) snapshot() []browserCookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.purgeExpired(time.Now())
	result := make([]browserCookie, 0, len(j.entries))
	for _, entry := range j.entries {
		result = append(result, entry)
	}
	sort.Slice(result, func(i, k int) bool { return result[i].order < result[k].order })
	return result
}

// HTTP-only crawls also discard expired metadata without a browser handoff.
func (j *crawlCookieJar) purgeExpired(now time.Time) {
	for key, entry := range j.entries {
		if !entry.Cookie.Expires.IsZero() && !entry.Cookie.Expires.After(now) {
			delete(j.entries, key)
		}
	}
}
