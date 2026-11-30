package anomaly

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"ffuuzz/internal/model"
)

type ConnectionResetDetector struct{}

func (*ConnectionResetDetector) Detect(ex model.Exchange, r model.ExchangeResult, _ *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectConnectionResets || r.Err == nil || r.ContextErr != nil || !r.RequestSent || isTimeoutError(r.Err) {
		return nil
	}
	if r.FailurePhase != model.PhaseResponseHeaders && r.FailurePhase != model.PhaseResponseBody {
		return nil
	}
	var op *net.OpError
	var dns *net.DNSError
	if errors.As(r.Err, &dns) || (errors.As(r.Err, &op) && op.Op == "dial") || errors.Is(r.Err, syscall.ECONNREFUSED) {
		return nil
	}
	kind := ""
	switch {
	case errors.Is(r.Err, syscall.ECONNRESET):
		kind = "reset"
	case errors.Is(r.Err, io.ErrUnexpectedEOF):
		kind = "unexpected_eof"
	case errors.Is(r.Err, io.EOF):
		kind = "eof"
	}
	if kind == "" {
		return nil
	}
	return []AnomalyHit{formalHit(ex, r, model.FindingConnectionError, "connection:"+kind+":"+r.FailurePhase, model.FindingDetails{ConnectionErrorKind: kind, ConnectionError: boundedText(r.Err.Error(), 256)})}
}

// A locator distinguishes repeated parameters, header values and JSON siblings.
type inputLocator struct {
	surface, key string
	index        int
}

type requestInputs struct {
	values         map[inputLocator]string
	bodyComparable bool
	bounded        bool
}

// changedInputs attributes only generated edits, then reads their actual sent values.
// Replay substitutions on unchanged locators cannot become mutation inputs.
func changedInputs(original, sent model.RequestData, beforeReplay *model.RequestData, bindings []model.ValueBinding) []string {
	generated := sent
	if beforeReplay != nil {
		generated = *beforeReplay
	}
	before := inputValues(original)
	prepared := inputValues(generated)
	actual := inputValues(sent)
	if !before.bounded || !prepared.bounded || !actual.bounded {
		return nil
	}
	after := map[string]bool{}
	for locator, v := range actual.values {
		if (locator.surface == "body" || locator.surface == "json") && (!before.bodyComparable || !prepared.bodyComparable || !actual.bodyComparable) {
			continue
		}
		candidate, exists := prepared.values[locator]
		if !exists || v == "" || len(v) > 2048 {
			continue
		}
		if old, exists := before.values[locator]; exists && (candidate == old || v == old) {
			continue
		}
		// Ordinary mutations must survive replay unchanged. A manually expanded
		// template is usable only when no stateful binding could overwrite it.
		if candidate != v && (!templateInputMatches(candidate, v) || boundInput(locator, bindings)) {
			continue
		}
		after[v] = true
	}
	result := make([]string, 0, len(after))
	for v := range after {
		result = append(result, v)
	}
	sort.Strings(result)
	if len(result) > 64 {
		result = result[:64]
	}
	return result
}

func templateInputMatches(template, actual string) bool {
	start := strings.Index(template, "{{")
	if start < 0 || !strings.HasPrefix(actual, template[:start]) {
		return false
	}
	actual = actual[start:]
	for start >= 0 {
		end := strings.Index(template[start+2:], "}}")
		if end < 0 {
			return false
		}
		template = template[start+2+end+2:]
		start = strings.Index(template, "{{")
		if start < 0 {
			return strings.HasSuffix(actual, template)
		}
		literal := template[:start]
		at := strings.Index(actual, literal)
		if at < 0 {
			return false
		}
		actual = actual[at+len(literal):]
	}
	return false
}

func boundInput(locator inputLocator, bindings []model.ValueBinding) bool {
	for _, binding := range bindings {
		target := binding.Target
		if locator.surface == "body" && (target.Location == "json" || target.Location == "form") || locator.surface == "path" && target.Location == "path" {
			return true
		}
		key := target.Key
		if target.Location == "header" {
			key = strings.ToLower(key)
		}
		if locator.surface == target.Location && locator.key == key && locator.index == target.Index {
			return true
		}
	}
	return false
}

func inputValues(req model.RequestData) requestInputs {
	inputs := requestInputs{values: make(map[inputLocator]string), bodyComparable: true, bounded: true}
	out := inputs.values
	add := func(surface, key string, index int, value string) {
		if inputs.bounded && len(value) <= 2048 {
			out[inputLocator{surface, key, index}] = value
			inputs.bounded = len(out) <= 4096
		}
	}
	addQuery := func(surface, raw string) {
		if len(raw) > 1<<20 {
			return
		}
		values, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		for key, list := range values {
			for i, value := range list {
				add(surface, key, i, value)
			}
		}
	}
	addQuery("query", req.Query)
	add("path", "", 0, req.Path)
	for key, list := range req.Headers {
		for i, value := range list {
			add("header", strings.ToLower(key), i, value)
		}
	}
	if req.BodyTruncated || len(req.BodyB64) > (1<<20)*2 {
		inputs.bodyComparable = false
		return inputs
	}
	body, err := base64.StdEncoding.DecodeString(req.BodyB64)
	if err != nil || len(body) > 1<<20 {
		inputs.bodyComparable = false
		return inputs
	}
	if len(body) <= 2048 {
		add("body", "", 0, string(body))
	}
	if strings.Contains(strings.ToLower(headerValue(req.Headers, "Content-Type")), "x-www-form-urlencoded") {
		addQuery("form", string(body))
	}
	if !json.Valid(body) {
		return inputs
	}
	// Token traversal preserves source order and rejects ambiguous duplicate keys.
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	nodes := 0
	pointerBytes := 0
	var walk func(string, int) bool
	walk = func(pointer string, depth int) bool {
		nodes++
		if nodes > 4096 || depth > 64 || !inputs.bounded {
			return false
		}
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		switch value := token.(type) {
		case string:
			add("json", pointer, 0, value)
		case json.Delim:
			keys := make(map[string]bool)
			for index := 0; decoder.More(); index++ {
				key := strconv.Itoa(index)
				if value == '{' {
					token, err := decoder.Token()
					if err != nil {
						return false
					}
					key = token.(string) // The complete document passed json.Valid.
					if keys[key] {
						return false
					}
					keys[key] = true
				}
				// Charge every derived pointer before escaping or copying its prefix.
				length := len(pointer) + 1 + len(key) + strings.Count(key, "~") + strings.Count(key, "/")
				if length > 4096 || length > (4<<20)-pointerBytes {
					inputs.bounded = false
					return false
				}
				pointerBytes += length
				key = strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
				if !walk(pointer+"/"+key, depth+1) {
					return false
				}
			}
			if _, err := decoder.Token(); err != nil {
				return false
			}
		}
		return inputs.bounded
	}
	inputs.bodyComparable = walk("", 0)
	return inputs
}

func inputBindings(ex model.Exchange) []model.ValueBinding {
	if ex.ReplayState == nil {
		return nil
	}
	return ex.ReplayState.Bindings
}

type RedirectDetector struct{}

func (*RedirectDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectRedirects || !CompleteResponse(r) || !ready(b) || r.StatusCode < 300 || r.StatusCode > 399 || r.StatusCode == 304 {
		return nil
	}
	location := headerValue(r.RespHeaders, "Location")
	if len(location) > 4096 || location == "" {
		return nil
	}
	base, err := url.Parse(b.TargetURL + ex.Request.Path)
	if err != nil {
		return nil
	}
	dest, err := url.Parse(location)
	if err != nil {
		return nil
	}
	dest = base.ResolveReference(dest)
	if !httpDestination(dest) || sameOrigin(base, dest) {
		return nil
	}
	for _, control := range b.Controls {
		prior, err := url.Parse(headerValue(control.RespHeaders, "Location"))
		if err == nil && sameOrigin(base.ResolveReference(prior), dest) {
			return nil
		}
	}
	for _, input := range changedInputs(b.OriginalRequest, ex.Request, r.RequestBeforeReplay, inputBindings(ex)) {
		decoded := input
		for layer := 0; layer < 3; layer++ {
			v, err := url.Parse(decoded)
			if err == nil {
				if strings.HasPrefix(decoded, "//") {
					v.Scheme = base.Scheme
				}
				if httpDestination(v) && sameOrigin(v, dest) {
					return []AnomalyHit{formalHit(ex, r, model.FindingOpenRedirect, ruleID("redirect", origin(dest)), model.FindingDetails{RedirectLocation: strings.Clone(location), RedirectInput: input})}
				}
			}
			next, err := url.QueryUnescape(decoded)
			if err != nil || next == decoded {
				break
			}
			decoded = next
		}
	}
	return nil
}

func httpDestination(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}
func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else if strings.EqualFold(u.Scheme, "http") {
			port = "80"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}
func sameOrigin(a, b *url.URL) bool { return origin(a) == origin(b) }

type ReflectionDetector struct{}

func (*ReflectionDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectReflections || !CompleteResponse(r) || !ready(b) || len(r.RespBody) == 0 || len(r.RespBody) > maxCompareBody {
		return nil
	}
	var hits []AnomalyHit
	matchedMarkers := map[string]bool{}
	for _, input := range changedInputs(b.OriginalRequest, ex.Request, r.RequestBeforeReplay, inputBindings(ex)) {
		if len(input) < 8 {
			continue
		}
		marker := input
		if c.ReflectionMarker != "" {
			if len(c.ReflectionMarker) < 8 || !strings.Contains(input, c.ReflectionMarker) {
				continue
			}
			marker = c.ReflectionMarker
			originalQuery, _ := url.QueryUnescape(b.OriginalRequest.Query)
			originalBody, _ := base64.StdEncoding.DecodeString(b.OriginalRequest.BodyB64)
			if strings.Contains(originalQuery, marker) || strings.Contains(string(originalBody), marker) || strings.Contains(b.OriginalRequest.Path, marker) {
				continue
			}
			oldHeader := false
			for _, values := range b.OriginalRequest.Headers {
				for _, value := range values {
					oldHeader = oldHeader || strings.Contains(value, marker)
				}
			}
			if oldHeader {
				continue
			}
		}
		if matchedMarkers[marker] {
			continue
		}
		representation, encoding := marker, "raw"
		pos := bytes.Index(r.RespBody, []byte(representation))
		if pos < 0 {
			ct := strings.ToLower(headerValue(r.RespHeaders, "Content-Type"))
			if strings.Contains(ct, "html") {
				representation, encoding = html.EscapeString(marker), "html_escaped"
			}
			if strings.Contains(ct, "json") {
				encoded, _ := json.Marshal(marker)
				representation, encoding = string(encoded[1:len(encoded)-1]), "json_escaped"
			}
			pos = bytes.Index(r.RespBody, []byte(representation))
		}
		if pos < 0 {
			continue
		}
		seen := false
		for _, control := range b.Controls {
			seen = seen || bytes.Contains(control.RespBody, []byte(marker)) || bytes.Contains(control.RespBody, []byte(representation))
		}
		if seen {
			continue
		}
		matchedMarkers[marker] = true
		hits = append(hits, formalHit(ex, r, model.FindingReflection, ruleID("reflection:"+encoding, marker), model.FindingDetails{ReflectedInput: marker, ReflectionOffset: pos, ReflectionEncoding: encoding, ReflectionContext: matchSnippet(r.RespBody, pos, pos+len(representation))}))
		if len(hits) >= 16 {
			break
		}
	}
	return hits
}
