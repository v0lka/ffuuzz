// Package crawler runs bounded HTTP and browser discovery jobs.
package crawler

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"ffuuzz/internal/model"
	"golang.org/x/net/http/httpguts"
)

const maxCrawlURLBytes = 8192

func Normalize(c model.CrawlConfig) (model.CrawlConfig, error) {
	u, err := parseURL(c.TargetURL)
	if err != nil {
		return c, err
	}
	if c.Mode == "" {
		c.Mode = "http"
	}
	if c.Mode != "http" && c.Mode != "browser" {
		return c, fmt.Errorf("mode must be http or browser")
	}
	if c.Mode == "http" {
		u.Fragment = ""
	}
	c.TargetURL = u.String()
	if c.PathPrefix == "" {
		c.PathPrefix = "/"
	}
	if !strings.HasPrefix(c.PathPrefix, "/") || strings.ContainsAny(c.PathPrefix, "%\\?#\x00\r\n") {
		return c, fmt.Errorf("invalid path_prefix")
	}
	if path.Clean(c.PathPrefix) != strings.TrimSuffix(c.PathPrefix, "/") && c.PathPrefix != "/" {
		return c, fmt.Errorf("path_prefix must not contain dot or empty segments")
	}
	if c.MaxDepth == nil {
		n := 3
		c.MaxDepth = &n
	}
	if *c.MaxDepth < 0 || *c.MaxDepth > 20 {
		return c, fmt.Errorf("max_depth must be between 0 and 20")
	}
	if c.MaxRequests == 0 {
		c.MaxRequests = 1000
	}
	if c.MaxRequests < 1 || c.MaxRequests > 10000 {
		return c, fmt.Errorf("max_requests must be between 1 and 10000")
	}
	if c.RPS == 0 {
		c.RPS = 5
	}
	if math.IsNaN(c.RPS) || math.IsInf(c.RPS, 0) || c.RPS < 0.1 || c.RPS > 1000 {
		return c, fmt.Errorf("rps must be between 0.1 and 1000")
	}
	if c.DurationSec == 0 {
		c.DurationSec = 300
	}
	if c.DurationSec < 1 || c.DurationSec > 3600 {
		return c, fmt.Errorf("duration_sec must be between 1 and 3600")
	}
	if c.RequestTimeoutMS == 0 {
		c.RequestTimeoutMS = 10000
	}
	if c.RequestTimeoutMS < 100 || c.RequestTimeoutMS > 120000 {
		return c, fmt.Errorf("request_timeout_ms must be between 100 and 120000")
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = 1 << 20
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 8<<20 {
		return c, fmt.Errorf("max_body_bytes must be between 1024 and 8388608")
	}
	if c.RespectRobots == nil {
		b := true
		c.RespectRobots = &b
	}
	if c.UserAgent == "" {
		c.UserAgent = "FFUUZZ-Crawler/1.0"
	}
	if len(c.UserAgent) > 256 || !httpguts.ValidHeaderFieldValue(c.UserAgent) {
		return c, fmt.Errorf("invalid user_agent")
	}
	if c.BrowserWaitMS == 0 {
		c.BrowserWaitMS = 1000
	}
	if c.BrowserWaitMS < 0 || c.BrowserWaitMS > 10000 {
		return c, fmt.Errorf("browser_wait_ms must be between 0 and 10000")
	}
	// Browser setup is bounded and uses the same network policy as discovery.
	if len(c.BrowserSteps) > 20 || len(c.BrowserReadySelector) > 1024 || !utf8.ValidString(c.BrowserReadySelector) || strings.ContainsRune(c.BrowserReadySelector, '\x00') {
		return c, fmt.Errorf("invalid browser steps or ready selector")
	}
	if c.Mode != "browser" && (len(c.BrowserSteps) != 0 || c.BrowserReadySelector != "" || c.BrowserStepTimeoutMS != 0) {
		return c, fmt.Errorf("browser setup requires browser mode")
	}
	if len(c.BrowserSteps) > 0 && c.BrowserSteps[0].Action != "navigate" {
		return c, fmt.Errorf("browser steps must start with navigate")
	}
	if c.Mode == "browser" {
		if c.BrowserStepTimeoutMS == 0 {
			c.BrowserStepTimeoutMS = 10000
		}
		if c.BrowserStepTimeoutMS < 100 || c.BrowserStepTimeoutMS > 120000 {
			return c, fmt.Errorf("browser_step_timeout_ms must be between 100 and 120000")
		}
	}
	origins := []string{origin(u)}
	seen := map[string]bool{origin(u): true}
	// A normalized config includes the target origin and is validated again by
	// the service. The limit counts additional origins, not this implicit one.
	if len(c.ScopeOrigins) > 17 {
		return c, fmt.Errorf("at most 16 additional scope origins")
	}
	for _, raw := range c.ScopeOrigins {
		v, err := parseURL(raw)
		if err != nil || v.RawQuery != "" || v.Fragment != "" || (v.Path != "" && v.Path != "/") {
			return c, fmt.Errorf("scope_origins must contain HTTP(S) origins")
		}
		key := origin(v)
		if !seen[key] {
			origins = append(origins, key)
			seen[key] = true
		}
	}
	if len(origins) > 17 {
		return c, fmt.Errorf("at most 16 additional scope origins")
	}
	c.ScopeOrigins = origins
	if !inScope(c, u) {
		return c, fmt.Errorf("target is outside path_prefix")
	}
	for _, step := range c.BrowserSteps {
		if len(step.Selector) > 1024 || len(step.Value) > 4096 || !utf8.ValidString(step.Selector) || !utf8.ValidString(step.Value) || strings.ContainsRune(step.Selector, '\x00') {
			return c, fmt.Errorf("invalid browser step fields")
		}
		switch step.Action {
		case "navigate":
			v, err := parseURL(step.URL)
			if err != nil || !inScope(c, v) || origin(v) != origin(u) || step.Selector != "" || step.Value != "" {
				return c, fmt.Errorf("browser navigation must stay within target origin and path scope")
			}
		case "fill", "click", "wait_visible":
			if strings.TrimSpace(step.Selector) == "" || step.URL != "" || (step.Action != "fill" && step.Value != "") {
				return c, fmt.Errorf("invalid browser selector action")
			}
		default:
			return c, fmt.Errorf("unsupported browser action")
		}
	}
	if err := validHeaders(c.Headers); err != nil {
		return c, err
	}
	if len(c.AllowedMethods) == 0 {
		c.AllowedMethods = []string{http.MethodGet, http.MethodHead}
	}
	if len(c.AllowedMethods) > 10 {
		return c, fmt.Errorf("too many allowed_methods")
	}
	for _, method := range c.AllowedMethods {
		if !httpguts.ValidHeaderFieldName(method) || method == http.MethodConnect || method == http.MethodTrace {
			return c, fmt.Errorf("invalid allowed method")
		}
	}
	if len(c.Cookies) > 100 {
		return c, fmt.Errorf("too many cookies")
	}
	for k, v := range c.Cookies {
		cookie := http.Cookie{Name: k, Value: v}
		if cookie.Valid() != nil || !httpguts.ValidHeaderFieldName(k) || strings.ContainsAny(v, ";\r\n\x00") || len(v) > 4096 {
			return c, fmt.Errorf("invalid cookie")
		}
	}
	cookieBytes := 0
	for k, v := range c.Cookies {
		cookieBytes += len(k) + len(v) + 2
	}
	if cookieBytes > 32<<10 {
		return c, fmt.Errorf("cookies exceed header limit")
	}
	if len(c.Login) > 10 {
		return c, fmt.Errorf("at most 10 login steps")
	}
	loginBytes := 0
	for _, step := range c.Login {
		v, err := parseURL(step.URL)
		if err != nil || !inScope(c, v) || origin(v) != origin(u) {
			return c, fmt.Errorf("login URLs must be within target scope and origin")
		}
		if !httpguts.ValidHeaderFieldName(step.Method) || step.Method == http.MethodConnect || step.Method == http.MethodTrace {
			return c, fmt.Errorf("invalid login method")
		}
		if err := validHeaders(step.Headers); err != nil {
			return c, err
		}
		if len(step.BodyB64) > base64.StdEncoding.EncodedLen(c.MaxBodyBytes) {
			return c, fmt.Errorf("login body exceeds limit")
		}
		b, err := base64.StdEncoding.DecodeString(step.BodyB64)
		// Different decoded sizes can have the same encoded length.
		loginBytes += len(b)
		if err != nil || len(b) > c.MaxBodyBytes || loginBytes > 8<<20 {
			return c, fmt.Errorf("invalid or oversized login body")
		}
		if step.ExpectStatus != 0 && (step.ExpectStatus < 200 || step.ExpectStatus > 399) {
			return c, fmt.Errorf("invalid login expect_status")
		}
	}
	// Jobs retain their own config after the HTTP request has completed.
	c.Headers = http.Header(c.Headers).Clone()
	cookies := make(map[string]string, len(c.Cookies))
	for k, v := range c.Cookies {
		cookies[k] = v
	}
	c.Cookies = cookies
	c.AllowedMethods = append([]string(nil), c.AllowedMethods...)
	c.Login = append([]model.CrawlLoginStep(nil), c.Login...)
	c.BrowserSteps = append([]model.CrawlBrowserStep(nil), c.BrowserSteps...)
	for i := range c.Login {
		c.Login[i].Headers = http.Header(c.Login[i].Headers).Clone()
	}
	depth := *c.MaxDepth
	c.MaxDepth = &depth
	robots := *c.RespectRobots
	c.RespectRobots = &robots
	return c, nil
}

func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxCrawlURLBytes || u == nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || strings.ContainsAny(raw, "\r\n\x00") {
		return nil, fmt.Errorf("URL must be HTTP(S) without user credentials")
	}
	if u.Port() != "" {
		p, err := strconv.Atoi(u.Port())
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid URL port")
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

func origin(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	p := u.Port()
	// Browsers canonicalize numeric ports. Match the origin without rewriting the URL.
	if n, err := strconv.Atoi(p); err == nil && n >= 1 && n <= 65535 {
		p = strconv.Itoa(n)
	}
	defaultPort := (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443")
	if p != "" && !defaultPort {
		h += ":" + p
	}
	return u.Scheme + "://" + h
}

func inScope(c model.CrawlConfig, u *url.URL) bool {
	// Discovered links must not supply their own URL credentials.
	if u == nil || u.User != nil {
		return false
	}
	found := false
	for _, allowed := range c.ScopeOrigins {
		if origin(u) == allowed {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	prefix := strings.TrimSuffix(c.PathPrefix, "/")
	if prefix == "" {
		return true
	}
	return pathInScope(prefix, u.Path)
}

// Check possible server interpretations without changing the forwarded URL.
func pathInScope(prefix, p string) bool {
	within := func(p string) bool {
		p = path.Clean(p)
		return p == prefix || strings.HasPrefix(p, prefix+"/")
	}
	for range 8 {
		if !within(p) || !within(strings.ReplaceAll(p, "\\", "/")) {
			return false
		}
		if !strings.Contains(p, "%") {
			return true
		}
		decoded, err := url.PathUnescape(p)
		if err != nil {
			return false
		}
		p = decoded
	}
	// Ambiguous paths that exceed the decoding budget fail closed.
	return false
}

func validHeaders(h map[string][]string) error {
	n := 0
	for k, vv := range h {
		lower := strings.ToLower(k)
		if !httpguts.ValidHeaderFieldName(k) || lower == "host" || lower == "content-length" || lower == "transfer-encoding" || lower == "connection" || lower == "proxy-authorization" {
			return fmt.Errorf("invalid or transport-managed header")
		}
		for _, v := range vv {
			n += len(k) + len(v)
			if !httpguts.ValidHeaderFieldValue(v) || n > 32<<10 {
				return fmt.Errorf("invalid or oversized headers")
			}
		}
	}
	return nil
}
