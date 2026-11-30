package replayer

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/net/publicsuffix"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

// ExtractionRule is the shared response-extraction contract.
type ExtractionRule = model.ResponseExtractionRule

// WorkerContext owns cookie and variable state for one caller-owned replay context.
type WorkerContext struct {
	CookieJar           *cookiejar.Jar
	Variables           map[string]string
	Client              *http.Client
	incompleteVariables map[string]bool // missing body captures from incomplete responses
	logger              zerolog.Logger
	state               *stateful.Runtime // scoped to a single session, never shared across workers
}

// NewWorkerContext creates an isolated worker context with its own cookie jar and HTTP client.
func NewWorkerContext(timeout time.Duration, logger zerolog.Logger) *WorkerContext {
	// Reject cookies for shared public suffixes.
	jar, err := cookiejar.New(&cookiejar.Options{
		PublicSuffixList: publicsuffix.List,
	})
	if err != nil {
		logger.Warn().Err(err).Msg("failed to create cookie jar, continuing without cookie storage")
		jar = nil
	}
	return &WorkerContext{
		CookieJar: jar,
		Variables: make(map[string]string),
		Client: &http.Client{
			Transport: replayTransport,
			Jar:       jar,
			Timeout:   timeout,
		},
		logger: logger,
	}
}

const maxRequestBody = model.MaxHTTPRequestBytes

// Standalone artifact replay keeps the hard transport ceiling; campaigns inject
// their resolved generation limits before any workers or controls are started.
func replayRequestLimits(limits model.HTTPRequestLimits) model.HTTPRequestLimits {
	if limits.MaxBodyLen <= 0 || limits.MaxBodyLen > maxRequestBody {
		limits.MaxBodyLen = maxRequestBody
	}
	if limits.MaxURLLen <= 0 {
		limits.MaxURLLen = maxRequestBody
	}
	if limits.MaxHdrLen <= 0 {
		limits.MaxHdrLen = maxRequestBody
	}
	return limits
}

// Check combined target length and individual header values after all substitutions.
func checkRequestFields(req model.RequestData, limits model.HTTPRequestLimits) error {
	if req.RequestTargetLength() > limits.MaxURLLen {
		return fmt.Errorf("request target exceeds %d bytes", limits.MaxURLLen)
	}
	for _, values := range req.Headers {
		for _, value := range values {
			if len(value) > limits.MaxHdrLen {
				return fmt.Errorf("request header value exceeds %d bytes", limits.MaxHdrLen)
			}
		}
	}
	return nil
}

// ApplySubstitutions works on decoded body bytes, preserving binary content.
// Values are inserted once; placeholders in an extracted value are not expanded.
func (wc *WorkerContext) ApplySubstitutions(ex *model.Exchange) error {
	_, err := wc.prepareRequest(ex, replayRequestLimits(model.HTTPRequestLimits{}))
	return err
}

// Return owned body bytes for replay instead of decoding the updated base64 twice.
func (wc *WorkerContext) prepareRequest(ex *model.Exchange, limits model.HTTPRequestLimits) ([]byte, error) {
	// Bound requests require the state of their enclosing session.
	if ex.ReplayState != nil && len(ex.ReplayState.Bindings) > 0 {
		if wc.state == nil {
			return nil, stateful.ErrUnresolved
		}
	}
	var err error
	ex.Request.Path, err = wc.substituteBounded(ex.Request.Path, limits.MaxURLLen)
	if err != nil {
		return nil, err
	}
	ex.Request.Query, err = wc.substituteBounded(ex.Request.Query, limits.MaxURLLen)
	if err != nil {
		return nil, err
	}
	body, err := decodeRequestBody(ex.Request, limits.MaxBodyLen)
	if err != nil {
		return nil, err
	}
	// Most mutated bodies have no placeholders; retain their decoded bytes.
	if (len(wc.Variables) > 0 || len(wc.incompleteVariables) > 0) && bytes.Contains(body, []byte("{{")) {
		original := string(body)
		substituted, err := wc.substituteBounded(original, limits.MaxBodyLen)
		if err != nil {
			return nil, err
		}
		if substituted != original {
			body = []byte(substituted)
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(body)
		}
	}
	// Keep the same canonical artifact representation, including unusual inputs.
	ex.Request.BodyB64 = canonicalRequestBody(ex.Request.BodyB64, body)
	for k, vals := range ex.Request.Headers {
		for i, v := range vals {
			vals[i], err = wc.substituteBounded(v, limits.MaxHdrLen)
			if err != nil {
				return nil, err
			}
		}
		ex.Request.Headers[k] = vals
	}
	// Refresh after manual templates so response values are inserted exactly once.
	if wc.state != nil {
		previousBody := ex.Request.BodyB64
		if err := wc.state.Apply(ex); err != nil {
			return nil, err
		}
		if previousBody != ex.Request.BodyB64 {
			return decodeRequestBody(ex.Request, limits.MaxBodyLen)
		}
	}
	return body, nil
}

// The caller has validated encoded against body. Only CR/LF and unused padding
// bits can differ from EncodeToString; checking length and the tail avoids a copy.
func canonicalRequestBody(encoded string, body []byte) string {
	if len(encoded) == base64.StdEncoding.EncodedLen(len(body)) {
		remainder := len(body) % 3
		if remainder == 0 {
			return encoded
		}
		var tail [4]byte
		base64.StdEncoding.Encode(tail[:], body[len(body)-remainder:])
		if encoded[len(encoded)-4:] == string(tail[:]) {
			return encoded
		}
	}
	return base64.StdEncoding.EncodeToString(body)
}

func decodeRequestBody(req model.RequestData, limit int) ([]byte, error) {
	if req.BodyTruncated {
		return nil, fmt.Errorf("cannot replay a truncated request body")
	}
	if len(req.BodyB64) > base64.StdEncoding.EncodedLen(limit) {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	b, err := base64.StdEncoding.DecodeString(req.BodyB64)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 request body: %w", err)
	}
	if len(b) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return b, nil
}

func (wc *WorkerContext) substituteBounded(s string, limit int) (string, error) {
	// Immutable strings need no builder when no replacement is possible.
	if !strings.Contains(s, "{{") || len(wc.Variables) == 0 && len(wc.incompleteVariables) == 0 {
		if len(s) > limit {
			return "", fmt.Errorf("expanded request field exceeds %d bytes", limit)
		}
		return s, nil
	}
	var out strings.Builder
	appendPart := func(v string) error {
		if len(v) > limit-out.Len() {
			return fmt.Errorf("expanded request field exceeds %d bytes", limit)
		}
		out.WriteString(v)
		return nil
	}
	for {
		start := strings.Index(s, "{{")
		if start < 0 {
			if err := appendPart(s); err != nil {
				return "", err
			}
			break
		}
		end := strings.Index(s[start+2:], "}}")
		if end < 0 {
			if err := appendPart(s); err != nil {
				return "", err
			}
			break
		}
		end += start + 2
		if err := appendPart(s[:start]); err != nil {
			return "", err
		}
		name := s[start+2 : end]
		value, ok := wc.Variables[name]
		if !ok && wc.incompleteVariables[name] {
			return "", fmt.Errorf("variable %q is unavailable after an incomplete response", name)
		}
		if !ok {
			value = s[start : end+2]
		}
		if err := appendPart(value); err != nil {
			return "", err
		}
		s = s[end+2:]
	}
	return out.String(), nil
}

// Prepared rules are local to one replay; response processing never recompiles them.
type compiledExtractionRule struct {
	rule       ExtractionRule
	expression *regexp.Regexp
}

func prepareExtractionRules(rules []ExtractionRule) ([]compiledExtractionRule, error) {
	if len(rules) > 64 {
		return nil, fmt.Errorf("at most 64 extraction rules are supported")
	}
	result := make([]compiledExtractionRule, 0, len(rules))
	for i, rule := range rules {
		expression, err := rule.Compile()
		if err != nil {
			return nil, fmt.Errorf("extraction rule %d: %w", i, err)
		}
		result = append(result, compiledExtractionRule{rule, expression})
	}
	return result, nil
}

// ExtractVariables accepts complete standalone responses and skips invalid rules.
func (wc *WorkerContext) ExtractVariables(resp *http.Response, body []byte, rules []ExtractionRule) error {
	for _, rule := range rules {
		prepared, err := prepareExtractionRules([]ExtractionRule{rule})
		if err == nil {
			if err := wc.extractVariables(resp, body, prepared, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Copy only captured values; incomplete bodies cannot invent or refresh tokens.
func (wc *WorkerContext) extractVariables(resp *http.Response, body []byte, rules []compiledExtractionRule, bodyComplete bool) error {
	for _, prepared := range rules {
		var source string
		var indices []int
		if prepared.rule.Source == "header" {
			if resp == nil {
				continue
			}
			source = resp.Header.Get(prepared.rule.Header)
			indices = prepared.expression.FindStringSubmatchIndex(source)
		} else {
			if !bodyComplete {
				if _, valid := wc.Variables[prepared.rule.Name]; !valid {
					if wc.incompleteVariables == nil {
						wc.incompleteVariables = make(map[string]bool)
					}
					wc.incompleteVariables[prepared.rule.Name] = true
				}
				continue
			}
			indices = prepared.expression.FindSubmatchIndex(body)
		}
		if len(indices) < 4 {
			continue
		}
		start, end := indices[2], indices[3]
		// Check value bytes before allocation; unmatched optional captures are empty.
		used := max(0, end-start)
		for name, value := range wc.Variables {
			if name != prepared.rule.Name {
				used += len(value)
			}
		}
		if used > MaxSessionResponseMemory {
			return fmt.Errorf("extracted variables exceed session memory limit: %w", ErrResponseMemory)
		}
		value := ""
		if start >= 0 {
			if prepared.rule.Source == "header" {
				value = strings.Clone(source[start:end])
			} else {
				value = string(body[start:end])
			}
		}
		wc.Variables[prepared.rule.Name] = value
		delete(wc.incompleteVariables, prepared.rule.Name)
	}
	return nil
}

// UpdateCookies delegates cookie management to the jar for a given URL.
func (wc *WorkerContext) UpdateCookies(resp *http.Response, reqURL *url.URL) {
	if wc.CookieJar != nil && resp != nil {
		cookies := resp.Cookies()
		wc.CookieJar.SetCookies(reqURL, cookies)
	}
}
