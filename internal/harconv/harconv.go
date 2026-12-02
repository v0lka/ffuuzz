package harconv

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/google/uuid"

	"ffuuzz/internal/httputil"
	"ffuuzz/internal/model"
)

type Options struct {
	ExcludePatterns []string
}

type Stats struct {
	Entries  int
	Imported int
	Filtered int
}

type archive struct {
	Log struct {
		Version string  `json:"version"`
		Entries []entry `json:"entries"`
	} `json:"log"`
}

type entry struct {
	StartedDateTime string   `json:"startedDateTime"`
	Time            *float64 `json:"time"`
	Request         request  `json:"request"`
	Response        response `json:"response"`
	Timings         timings  `json:"timings"`
}

type header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type queryValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type cookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type postData struct {
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Encoding string `json:"encoding,omitempty"`
	Params   []struct {
		Name string `json:"name"`
		// A present empty value is a valid empty file; absence means no content.
		Value       *string `json:"value"`
		FileName    string  `json:"fileName,omitempty"`
		ContentType string  `json:"contentType,omitempty"`
	} `json:"params,omitempty"`
}

type request struct {
	BodySize    int64        `json:"bodySize"`
	Method      string       `json:"method"`
	URL         string       `json:"url"`
	Headers     []header     `json:"headers"`
	QueryString []queryValue `json:"queryString"`
	Cookies     []cookie     `json:"cookies"`
	PostData    *postData    `json:"postData,omitempty"`
}

type content struct {
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Encoding string `json:"encoding,omitempty"`
}

type response struct {
	Status  int      `json:"status"`
	Headers []header `json:"headers"`
	Content content  `json:"content"`
}

type timings struct {
	Blocked float64 `json:"blocked"`
	DNS     float64 `json:"dns"`
	Connect float64 `json:"connect"`
	Send    float64 `json:"send"`
	Wait    float64 `json:"wait"`
	Receive float64 `json:"receive"`
	SSL     float64 `json:"ssl"`
}

var staticExtensions = map[string]struct{}{
	".css": {}, ".js": {}, ".mjs": {}, ".map": {}, ".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {},
	".webp": {}, ".svg": {}, ".ico": {}, ".woff": {}, ".woff2": {}, ".ttf": {}, ".otf": {}, ".eot": {},
	".mp4": {}, ".webm": {}, ".mp3": {}, ".wav": {}, ".pdf": {},
}

// A synchronous parser retains its slot until it exits; cancellation creates no
// abandoned goroutines. Input limits bound JSON decoding between context checks.
var parseSlots = make(chan struct{}, 2)
var ErrAllFiltered = errors.New("HAR contains no importable entries after filtering")

func Parse(data []byte, opts Options) ([]model.RecordingSession, Stats, error) {
	return ParseContext(context.Background(), data, opts)
}

func ParseContext(ctx context.Context, data []byte, opts Options) ([]model.RecordingSession, Stats, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case parseSlots <- struct{}{}:
		defer func() { <-parseSlots }()
	case <-ctx.Done():
		return nil, Stats{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, Stats{}, err
	}
	if len(data) > 10<<20 {
		return nil, Stats{}, fmt.Errorf("HAR exceeds 10 MiB")
	}
	patterns, err := compileExcludePatterns(opts.ExcludePatterns)
	if err != nil {
		return nil, Stats{}, err
	}
	var har archive
	// Decode one permitted UTF-8 BOM without changing the original archive identity.
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &har); err != nil {
		return nil, Stats{}, fmt.Errorf("parse HAR JSON: %w", err)
	}
	if len(har.Log.Entries) > 10000 {
		return nil, Stats{}, fmt.Errorf("HAR exceeds 10000 entries")
	}
	if len(har.Log.Entries) == 0 {
		return nil, Stats{}, fmt.Errorf("HAR contains no entries")
	}
	if har.Log.Version != "1.2" {
		return nil, Stats{}, fmt.Errorf("unsupported HAR version %q: expected 1.2", har.Log.Version)
	}

	type grouped struct {
		target  model.TargetInfo
		entries []model.Exchange
	}
	groups := make(map[string]*grouped)
	stats := Stats{Entries: len(har.Log.Entries)}
	archiveHash := sha256.Sum256(data)

	for i, item := range har.Log.Entries {
		if err := ctx.Err(); err != nil {
			return nil, stats, err
		}
		if !validMethod(item.Request.Method) {
			return nil, stats, fmt.Errorf("entry %d: invalid HTTP request method", i)
		}
		u, err := url.Parse(item.Request.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return nil, stats, fmt.Errorf("entry %d: invalid request URL %q", i, item.Request.URL)
		}
		if shouldExclude(item, u, patterns) {
			stats.Filtered++
			continue
		}

		port, err := portForURL(u)
		if err != nil {
			return nil, stats, fmt.Errorf("entry %d: %w", i, err)
		}
		requestPath := u.EscapedPath()
		if requestPath == "" {
			requestPath = "/"
		}
		query := u.RawQuery
		if query == "" && len(item.Request.QueryString) > 0 {
			q := make(url.Values)
			for _, pair := range item.Request.QueryString {
				q.Add(pair.Name, pair.Value)
			}
			query = q.Encode()
		}

		startedAt, err := parseStartedAt(item.StartedDateTime)
		if err != nil {
			return nil, stats, fmt.Errorf("entry %d: %w", i, err)
		}
		ex, err := convertEntry(item, requestPath, query, startedAt, i)
		if err != nil {
			return nil, stats, fmt.Errorf("entry %d: %w", i, err)
		}
		ex.Request.ForceQuery = u.ForceQuery
		key := strings.Join([]string{strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), strconv.Itoa(port), requestPath}, "|")
		g := groups[key]
		if g == nil {
			g = &grouped{target: model.TargetInfo{Scheme: strings.ToLower(u.Scheme), Host: u.Hostname(), Port: port, Path: requestPath}}
			groups[key] = g
		}
		g.entries = append(g.entries, ex)
		stats.Imported++
	}

	if err := ctx.Err(); err != nil {
		return nil, stats, err
	}
	if len(groups) == 0 {
		return nil, stats, ErrAllFiltered
	}

	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	sessions := make([]model.RecordingSession, 0, len(keys))
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, stats, err
		}
		g := groups[key]
		sort.SliceStable(g.entries, func(i, j int) bool { return g.entries[i].StartedAt.Before(g.entries[j].StartedAt) })
		createdAt := g.entries[0].StartedAt
		if createdAt.IsZero() {
			createdAt = time.Unix(0, 0).UTC()
		}
		groupData, _ := json.Marshal(g.entries)
		groupHash := sha256.Sum256(groupData)
		name := fmt.Sprintf("ffuuzz-har:%s:%s:%s", key, hex.EncodeToString(archiveHash[:]), hex.EncodeToString(groupHash[:]))
		sessions = append(sessions, model.RecordingSession{
			SchemaVersion: 1,
			Kind:          model.RecordingIndependent,
			Source:        "har",
			ID:            uuid.NewSHA1(uuid.NameSpaceURL, []byte(name)).String(),
			CreatedAt:     createdAt,
			Target:        g.target,
			Entries:       g.entries,
			EntryCount:    len(g.entries),
		})
	}
	return sessions, stats, ctx.Err()
}

func convertEntry(item entry, requestPath, query string, startedAt time.Time, index int) (model.Exchange, error) {
	body, err := harBody(item.Request.PostData)
	if err != nil {
		return model.Exchange{}, fmt.Errorf("request body: %w", err)
	}
	respBody, err := contentBody(item.Response.Content)
	if err != nil {
		return model.Exchange{}, fmt.Errorf("response body: %w", err)
	}

	// Preserve repeated header order across different spellings of the same name.
	reqHeaders, err := headersMap(item.Request.Headers)
	if err != nil {
		return model.Exchange{}, err
	}
	respHeaders, err := headersMap(item.Response.Headers)
	if err != nil {
		return model.Exchange{}, err
	}
	if item.Response.Status != 0 && (item.Response.Status < 100 || item.Response.Status > 599) {
		return model.Exchange{}, fmt.Errorf("invalid response status")
	}
	if body.contentType != "" {
		for key := range reqHeaders {
			if strings.EqualFold(key, "Content-Type") {
				delete(reqHeaders, key)
			}
		}
		reqHeaders["Content-Type"] = []string{body.contentType}
	}
	if item.Request.PostData != nil && item.Request.PostData.MimeType != "" && firstHeader(reqHeaders, "Content-Type") == "" {
		if !httputil.ValidMediaType(item.Request.PostData.MimeType) {
			return model.Exchange{}, fmt.Errorf("invalid postData mimeType")
		}
		reqHeaders["Content-Type"] = []string{item.Request.PostData.MimeType}
	}
	if len(item.Request.Cookies) > 0 && firstHeader(reqHeaders, "Cookie") == "" {
		parts := make([]string, 0, len(item.Request.Cookies))
		for _, c := range item.Request.Cookies {
			cookie := &http.Cookie{Name: c.Name, Value: c.Value}
			if err := cookie.Valid(); err != nil {
				return model.Exchange{}, fmt.Errorf("invalid request cookie")
			}
			parts = append(parts, cookie.String())
		}
		reqHeaders["Cookie"] = []string{strings.Join(parts, "; ")}
	}

	reqBytes, _ := base64.StdEncoding.DecodeString(body.encoded)
	respBytes, _ := base64.StdEncoding.DecodeString(respBody)
	// Reconstructed forms have new wire bytes; captured lengths cannot describe them.
	if body.reconstructed {
		for key := range reqHeaders {
			if strings.EqualFold(key, "Content-Length") {
				delete(reqHeaders, key)
			}
		}
		reqHeaders["Content-Length"] = []string{strconv.Itoa(len(reqBytes))}
	}
	fingerprint := fmt.Sprintf("%d|%s|%s|%s|%s", index, item.Request.Method, item.Request.URL, item.StartedDateTime, query)
	sum := sha256.Sum256([]byte(fingerprint))
	return model.Exchange{
		RequestID:  "har-" + hex.EncodeToString(sum[:8]),
		StartedAt:  startedAt,
		DurationMs: durationMs(item),
		Request: model.RequestData{
			Method:        item.Request.Method,
			Path:          requestPath,
			Query:         query,
			Headers:       reqHeaders,
			BodyB64:       body.encoded,
			BodyTruncated: !body.reconstructed && item.Request.BodySize > int64(len(reqBytes)),
		},
		Response: model.ResponseData{
			Status:        item.Response.Status,
			Headers:       respHeaders,
			BodyB64:       respBody,
			BodyTruncated: item.Response.Content.Size > int64(len(respBytes)),
		},
	}, nil
}

// Body provenance separates captured truncation from complete form reconstruction.
type harRequestBody struct {
	encoded       string
	contentType   string
	reconstructed bool
}

func harBody(post *postData) (out harRequestBody, err error) {
	if post == nil {
		return out, nil
	}
	text := post.Text
	if text == "" && len(post.Params) > 0 {
		media, _, err := mime.ParseMediaType(post.MimeType)
		if err != nil {
			return out, fmt.Errorf("invalid postData mimeType")
		}
		if media == "multipart/form-data" {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			material, _ := json.Marshal(post.Params)
			hash := sha256.Sum256(material)
			if err := writer.SetBoundary("ffuuzz-har-" + hex.EncodeToString(hash[:16])); err != nil {
				return out, err
			}
			for _, param := range post.Params {
				// MIME writer emits header values verbatim; validate reconstructed data.
				if !httpguts.ValidHeaderFieldValue(param.Name) || !httpguts.ValidHeaderFieldValue(param.FileName) || !httpguts.ValidHeaderFieldValue(param.ContentType) {
					return out, fmt.Errorf("invalid multipart part metadata")
				}
				if param.ContentType != "" {
					if _, _, err := mime.ParseMediaType(param.ContentType); err != nil {
						return out, fmt.Errorf("invalid multipart content type")
					}
				}
				if param.FileName != "" && param.Value == nil {
					return out, fmt.Errorf("multipart file content is missing")
				}
				h := make(textproto.MIMEHeader)
				params := map[string]string{"name": param.Name}
				if param.FileName != "" {
					params["filename"] = param.FileName
				}
				h.Set("Content-Disposition", mime.FormatMediaType("form-data", params))
				if param.ContentType != "" {
					h.Set("Content-Type", param.ContentType)
				}
				part, err := writer.CreatePart(h)
				if err != nil {
					return out, err
				}
				value := ""
				if param.Value != nil {
					value = *param.Value
				}
				if _, err := part.Write([]byte(value)); err != nil {
					return out, err
				}
			}
			if err := writer.Close(); err != nil {
				return out, err
			}
			return harRequestBody{encoded: base64.StdEncoding.EncodeToString(body.Bytes()), contentType: writer.FormDataContentType(), reconstructed: true}, nil
		}
		if media != "application/x-www-form-urlencoded" {
			return out, fmt.Errorf("postData params require a form MIME type")
		}
		values := make(url.Values)
		for _, p := range post.Params {
			value := ""
			if p.Value != nil {
				value = *p.Value
			}
			values.Add(p.Name, value)
		}
		text = values.Encode()
		out.reconstructed = true
	}
	if post.Encoding != "" && !strings.EqualFold(post.Encoding, "base64") {
		return out, fmt.Errorf("unsupported request encoding")
	}
	if strings.EqualFold(post.Encoding, "base64") {
		if _, err := base64.StdEncoding.DecodeString(text); err != nil {
			return out, fmt.Errorf("invalid base64: %w", err)
		}
		out.encoded = text
		return out, nil
	}
	out.encoded = base64.StdEncoding.EncodeToString([]byte(text))
	return out, nil
}

func contentBody(c content) (string, error) {
	if c.Encoding != "" && !strings.EqualFold(c.Encoding, "base64") {
		return "", fmt.Errorf("unsupported response encoding")
	}
	if c.Text == "" {
		return "", nil
	}
	if strings.EqualFold(c.Encoding, "base64") {
		if _, err := base64.StdEncoding.DecodeString(c.Text); err != nil {
			return "", fmt.Errorf("invalid base64: %w", err)
		}
		return c.Text, nil
	}
	return base64.StdEncoding.EncodeToString([]byte(c.Text)), nil
}

type excludePattern struct {
	text string
	glob *regexp.Regexp
}

// Compile bounded globs once rather than once per entry and pattern.
func compileExcludePatterns(patterns []string) ([]excludePattern, error) {
	if len(patterns) > 64 {
		return nil, fmt.Errorf("at most 64 exclude patterns allowed")
	}
	var compiled []excludePattern
	for _, pattern := range patterns {
		if len(pattern) > 2048 {
			return nil, fmt.Errorf("exclude pattern exceeds 2048 bytes")
		}
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		p := excludePattern{text: pattern}
		if strings.ContainsAny(pattern, "*?") {
			expr := regexp.QuoteMeta(pattern)
			expr = strings.ReplaceAll(expr, `\*`, `.*`)
			expr = strings.ReplaceAll(expr, `\?`, `.`)
			var err error
			p.glob, err = regexp.Compile(`^` + expr + `$`)
			if err != nil {
				return nil, fmt.Errorf("invalid exclude pattern")
			}
		}
		compiled = append(compiled, p)
	}
	return compiled, nil
}

func shouldExclude(item entry, u *url.URL, patterns []excludePattern) bool {
	if strings.EqualFold(item.Request.Method, "OPTIONS") {
		return true
	}
	p := strings.ToLower(u.Path)
	if path.Base(p) == "favicon.ico" {
		return true
	}
	if _, ok := staticExtensions[strings.ToLower(path.Ext(p))]; ok {
		return true
	}
	mime := strings.ToLower(item.Response.Content.MimeType)
	if strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "font/") || strings.Contains(mime, "text/css") || strings.Contains(mime, "javascript") {
		return true
	}
	for _, pattern := range patterns {
		if pattern.matches(u.Path) || pattern.matches(u.String()) {
			return true
		}
	}
	return false
}

func (p excludePattern) matches(value string) bool {
	if p.glob == nil {
		return strings.Contains(value, p.text)
	}
	return p.glob.MatchString(value)
}

func headersMap(items []header) (map[string][]string, error) {
	out := make(map[string][]string)
	for _, h := range items {
		if !httpguts.ValidHeaderFieldName(h.Name) || !httpguts.ValidHeaderFieldValue(h.Value) {
			return nil, fmt.Errorf("invalid HTTP header")
		}
		name := textproto.CanonicalMIMEHeaderKey(h.Name)
		out[name] = append(out[name], h.Value)
	}
	return out, nil
}

func firstHeader(headers map[string][]string, name string) string {
	for k, values := range headers {
		if strings.EqualFold(k, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

func parseStartedAt(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, fmt.Errorf("startedDateTime is required")
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid startedDateTime %q: %w", raw, err)
	}
	return t, nil
}

func durationMs(item entry) int64 {
	total := 0.0
	if item.Time != nil && *item.Time >= 0 && !math.IsNaN(*item.Time) && !math.IsInf(*item.Time, 0) {
		total = *item.Time
	} else {
		// HAR SSL is a subset of connect, so it must not be counted twice.
		for _, v := range []float64{item.Timings.Blocked, item.Timings.DNS, item.Timings.Connect, item.Timings.Send, item.Timings.Wait, item.Timings.Receive} {
			if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				total += v
			}
		}
	}
	if total >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(total))
}

func validMethod(method string) bool {
	// HTTP extension methods share the token grammar of header field names.
	return httpguts.ValidHeaderFieldName(method)
}

func portForURL(u *url.URL) (int, error) {
	if u.Scheme != "http" && u.Scheme != "https" {
		return 0, fmt.Errorf("unsupported URL scheme")
	}
	if raw := u.Port(); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 1 || p > 65535 {
			return 0, fmt.Errorf("invalid port %q", raw)
		}
		return p, nil
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return 80, nil
	case "https":
		return 443, nil
	default:
		return 0, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
}
