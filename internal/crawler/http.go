package crawler

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
	"github.com/temoto/robotstxt"
	"golang.org/x/net/html"
)

type page struct {
	url   string
	depth int
}

var errBlocked = errors.New("crawl request blocked by policy")

func (r *run) fetch(method, raw string, headers map[string][]string, body []byte) (*http.Response, []byte, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(r.ctx, method, raw, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	for k, vv := range headers {
		req.Header[k] = append([]string(nil), vv...)
	}
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	policyRead := r.isRobotsPolicyRead(req.Method, req.URL)
	client := r.client
	if policyRead {
		// Public policy reads must not alter the authenticated crawl session.
		policyClient := *client
		policyClient.Jar = nil
		client = &policyClient
	}
	resp, err := client.Do(req)
	if err != nil {
		// Client.Do wraps transport errors with the complete request URL.
		// Keep the cause for cancellation checks without logging URL secrets.
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = &url.Error{Op: requestErr.Op, URL: redactedURL(requestErr.URL), Err: requestErr.Err}
		}
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Header.Get("X-FFUUZZ-Crawl-Blocked") == "1" {
		return nil, nil, errBlocked
	}
	if resp.Header.Get("X-FFUUZZ-Crawl-Upstream-Error") == "1" {
		return nil, nil, fmt.Errorf("upstream request failed")
	}
	limit := r.cfg.MaxBodyBytes
	if policyRead {
		limit = robotsPolicyMaxBytes
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > limit {
		// An incomplete policy must never be interpreted as permission to crawl.
		if policyRead {
			return nil, nil, fmt.Errorf("robots.txt exceeds the policy body limit")
		}
		b = b[:limit]
		r.update(func(j *model.CrawlJob) {
			j.Partial = true
			j.Messages = appendBounded(j.Messages, "response exceeded body limit")
		})
	}
	return resp, b, nil
}

func (r *run) loadRobots() error {
	for _, o := range r.cfg.ScopeOrigins {
		resp, body, err := r.fetch(http.MethodGet, o+"/robots.txt", nil, nil)
		if err != nil {
			if r.limitReached.Load() {
				return ErrRequestLimit
			}
			return fmt.Errorf("cannot fetch robots.txt: %w", err)
		}
		// A server failure or rate limit cannot grant permission to crawl.
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return fmt.Errorf("robots.txt unavailable (HTTP %d)", resp.StatusCode)
		}
		// A robots redirect is not followed outside scope, and cannot silently
		// disable robots rules. 404 explicitly means no robots restrictions.
		data, err := robotstxt.FromStatusAndBytes(resp.StatusCode, body)
		if err != nil {
			return fmt.Errorf("cannot parse robots.txt: %w", err)
		}
		r.robots[o] = data.FindGroup(r.cfg.UserAgent)
	}
	return nil
}

func (r *run) crawlHTTP() error {
	maxDepth := *r.cfg.MaxDepth
	queue := make([][]string, maxDepth+1)
	queue[0] = []string{r.cfg.TargetURL}
	target, _ := url.Parse(r.cfg.TargetURL)
	bestDepth := map[string]int{crawlURLKey(target, false): 0}
	r.update(func(j *model.CrawlJob) { j.Stats.Discovered++ })
	for depth := 0; depth <= maxDepth; {
		if len(queue[depth]) == 0 {
			depth++
			continue
		}
		raw := queue[depth][0]
		queue[depth][0] = ""
		queue[depth] = queue[depth][1:]
		u, _ := url.Parse(raw)
		// A redirect can move an already queued URL to an earlier level.
		if bestDepth[crawlURLKey(u, false)] != depth {
			continue
		}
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
		resp, body, err := r.fetch(http.MethodGet, raw, nil, nil)
		if err != nil {
			if errors.Is(err, errBlocked) {
				continue
			}
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			r.update(func(j *model.CrawlJob) {
				j.Stats.Errors++
				j.Partial = true
				j.Messages = appendBounded(j.Messages, "page fetch failed")
			})
			continue
		}
		r.update(func(j *model.CrawlJob) { j.Stats.Visited++ })
		for v, redirect := range httpPageLinks(u, resp, body, depth < maxDepth, r.markLinkLimit) {
			if err := r.ctx.Err(); err != nil {
				return err
			}
			v.Fragment = ""
			if !inScope(r.cfg, v) || len(v.String()) > maxCrawlURLBytes {
				r.update(func(j *model.CrawlJob) { j.Stats.Skipped++ })
				continue
			}
			key := crawlURLKey(v, false)
			nextDepth := depth
			if !redirect {
				nextDepth++
			}
			previous, known := bestDepth[key]
			if known && previous <= nextDepth {
				continue
			}
			// Bound the frontier separately from actual upstream request limits.
			if !known && len(bestDepth) >= r.cfg.MaxRequests*4 {
				r.update(func(j *model.CrawlJob) { j.Partial = true })
				continue
			}
			bestDepth[key] = nextDepth
			queue[nextDepth] = append(queue[nextDepth], v.String())
			if !known {
				r.update(func(j *model.CrawlJob) { j.Stats.Discovered++ })
			}
		}
	}
	return nil
}

func (r *run) markLinkLimit() {
	r.update(func(j *model.CrawlJob) { j.Partial = true })
}

// Redirect locations are resolved against the request URL before body links.
func httpPageLinks(base *url.URL, resp *http.Response, body []byte, discover bool, onLimit func()) iter.Seq2[*url.URL, bool] {
	return func(yield func(*url.URL, bool) bool) {
		redirect := resp.StatusCode >= 300 && resp.StatusCode < 400
		if location := resp.Header.Get("Location"); redirect && location != "" {
			if v, err := base.Parse(location); err == nil && !yield(v, true) {
				return
			}
		}
		if !discover {
			return
		}
		media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if media == "text/html" || media == "application/xhtml+xml" {
			extractLinks(base, body, true, onLimit)(func(v *url.URL) bool { return yield(v, false) })
		} else if strings.Contains(media, "javascript") {
			for _, raw := range extractJSLinks(body) {
				if v, err := base.Parse(raw); err == nil && !yield(v, false) {
					return
				}
			}
		}
	}
}

// Canonicalization keeps query order and escaped paths, and retains SPA fragments in browser mode.
func crawlURLKey(u *url.URL, keepFragment bool) string {
	key := *u
	key.Fragment = ""
	key.Scheme = strings.ToLower(key.Scheme)
	o, _ := url.Parse(origin(&key))
	key.Host = o.Host
	if keepFragment && u.Fragment != "" {
		return key.String() + "#" + u.Fragment
	}
	return key.String()
}

func extractLinks(base *url.URL, body []byte, discoverScripts bool, onLimit func()) iter.Seq[*url.URL] {
	return func(yield func(*url.URL) bool) {
		doc, err := html.Parse(bytes.NewReader(body))
		if err != nil {
			return
		}
		resolvedBase := base
		// Only the first base with href participates; target-only bases do not reset it.
		var findBase func(*html.Node) bool
		findBase = func(n *html.Node) bool {
			if n.Type == html.ElementNode && n.Data == "base" && hasAttr(n, "href") {
				if v, err := base.Parse(attr(n, "href")); err == nil && (v.Scheme == "http" || v.Scheme == "https") && v.Host != "" {
					resolvedBase = v
				}
				return true
			}
			for child := n.FirstChild; child != nil; child = child.NextSibling {
				if findBase(child) {
					return true
				}
			}
			return false
		}
		findBase(doc)
		// Root-relative references need the base authority but never its path.
		rootBase := *resolvedBase
		rootBase.Path, rootBase.RawPath = "", ""
		baseFits := len(resolvedBase.String()) <= maxCrawlURLBytes
		basePath := resolvedBase.EscapedPath()
		basePathFits := len(basePath) <= maxCrawlURLBytes
		directory := *resolvedBase
		directoryFits := basePathFits
		if !basePathFits {
			// A relative path inherits the directory, not the final filename.
			end := strings.LastIndexByte(basePath, '/') + 1
			if end <= maxCrawlURLBytes {
				directory.RawPath = basePath[:end]
				directory.Path, _ = url.PathUnescape(directory.RawPath)
				directoryFits = true
			}
		}
		authorityFits := len(rootBase.Host) <= maxCrawlURLBytes && rootBase.User == nil
		resolve := func(raw string) *url.URL {
			if len(raw) > maxCrawlURLBytes {
				return nil
			}
			ref, err := url.Parse(raw)
			if err != nil {
				return nil
			}
			if ref.IsAbs() || ref.Host != "" {
				return resolvedBase.ResolveReference(ref)
			}
			if !authorityFits {
				return nil
			}
			if strings.HasPrefix(ref.EscapedPath(), "/") {
				return rootBase.ResolveReference(ref)
			}
			// Skip references that would repeatedly expand an oversized base.
			if ref.Path != "" {
				if !directoryFits {
					return nil
				}
				return directory.ResolveReference(ref)
			}
			if !basePathFits || !ref.ForceQuery && ref.RawQuery == "" && !baseFits {
				return nil
			}
			return resolvedBase.ResolveReference(ref)
		}
		// Count bounded candidates before scope and duplicate filtering.
		candidates := 0
		stopped := false
		addURL := func(u *url.URL) {
			if u == nil || len(u.String()) > maxCrawlURLBytes {
				return
			}
			// Report truncation only when another bounded candidate is found.
			if candidates == 10000 {
				onLimit()
				stopped = true
				return
			}
			candidates++
			stopped = !yield(u)
		}
		add := func(raw string) {
			if !stopped && raw != "" {
				addURL(resolve(raw))
			}
		}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if stopped {
				return
			}
			if n.Type == html.ElementNode {
				switch n.Data {
				case "a", "area":
					add(attr(n, "href"))
				case "script":
					if !discoverScripts {
						break
					}
					add(attr(n, "src"))
					for child := n.FirstChild; child != nil; child = child.NextSibling {
						if child.Type == html.TextNode {
							for _, raw := range extractJSLinks([]byte(child.Data)) {
								add(raw)
							}
						}
					}
				case "form":
					method := strings.ToUpper(attr(n, "method"))
					if method != "POST" && method != "DIALOG" {
						// An omitted action uses the document URL, independently of base href.
						action := attr(n, "action")
						u := resolve(action)
						if action == "" {
							copy := *base
							u = &copy
						}
						if u != nil {
							// GET replaces the query and preserves successful controls in tree order.
							var query strings.Builder
							collectForm(n, func(name, value string) {
								if query.Len() > 0 {
									query.WriteByte('&')
								}
								query.WriteString(url.QueryEscape(name))
								query.WriteByte('=')
								query.WriteString(url.QueryEscape(value))
							})
							u.RawQuery = query.String()
							addURL(u)
						}
					}
				}
			}
			for child := n.FirstChild; child != nil && !stopped; child = child.NextSibling {
				walk(child)
			}
		}
		walk(doc)
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

// collectForm reads static successful controls; it never invents a submit button click.
func collectForm(n *html.Node, add func(string, string)) {
	if n.Type == html.ElementNode && !disabledControl(n) {
		name := attr(n, "name")
		switch n.Data {
		case "input":
			typ := strings.ToLower(attr(n, "type"))
			if name != "" && typ != "submit" && typ != "image" && typ != "button" && typ != "file" && typ != "reset" && ((typ != "checkbox" && typ != "radio") || hasAttr(n, "checked")) {
				value := attr(n, "value")
				if (typ == "checkbox" || typ == "radio") && !hasAttr(n, "value") {
					value = "on"
				}
				add(name, value)
			}
		case "textarea":
			if name != "" {
				add(name, formLineBreaks(nodeText(n)))
			}
		case "select":
			if name != "" {
				collectOptions(n, add, name)
			}
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		collectForm(child, add)
	}
}

// Disabled fieldsets exclude their controls, except descendants of the first legend.
func disabledControl(n *html.Node) bool {
	if hasAttr(n, "disabled") {
		return true
	}
	child := n
	for parent := n.Parent; parent != nil; parent = parent.Parent {
		if parent.Data == "fieldset" && hasAttr(parent, "disabled") {
			var legend *html.Node
			for c := parent.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.Data == "legend" {
					legend = c
					break
				}
			}
			if child != legend {
				return true
			}
		}
		child = parent
	}
	return false
}

// A single select uses its last selected option, or the first enabled default.
func collectOptions(n *html.Node, add func(string, string), name string) {
	var options, selected []*html.Node
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "option" {
			options = append(options, node)
			if hasAttr(node, "selected") {
				selected = append(selected, node)
			}
			return
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	enabled := func(o *html.Node) bool {
		disabledGroup := o.Parent != nil && o.Parent.Data == "optgroup" && hasAttr(o.Parent, "disabled")
		return !hasAttr(o, "disabled") && !disabledGroup
	}
	if !hasAttr(n, "multiple") {
		if len(selected) > 0 {
			selected = selected[len(selected)-1:]
		} else if size, _ := strconv.Atoi(attr(n, "size")); size <= 1 {
			for _, o := range options {
				if enabled(o) {
					selected = []*html.Node{o}
					break
				}
			}
		}
	}
	for _, o := range selected {
		if !enabled(o) {
			continue
		}
		value := attr(o, "value")
		if !hasAttr(o, "value") {
			value = strings.Join(strings.Fields(nodeText(o)), " ")
		}
		add(name, formLineBreaks(value))
	}
}

// nodeText reads text content without markup or option labels.
func nodeText(n *html.Node) string {
	var text strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			text.WriteString(node.Data)
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return text.String()
}

// URL-encoded controls use CRLF independently of source HTML line endings.
func formLineBreaks(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r", "\n"), "\n", "\r\n")
}

// Static JS strings are hints, not an interpreter. Dynamic requests are captured
// by browser mode, where JavaScript actually executes in an isolated profile.
var jsURL = regexp.MustCompile("[\"'`]((?:https?://|/|\\./|\\.\\./)[^\"'`\\s<>]{1,1000})[\"'`]")

func extractJSLinks(body []byte) []string {
	matches := jsURL.FindAllSubmatch(body, 1000)
	links := make([]string, 0, len(matches))
	for _, m := range matches {
		links = append(links, string(m[1]))
	}
	return links
}
