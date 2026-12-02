package triage

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

const maxEvidenceBodyBytes = 64 << 10

// Default-deny projection: raw text, scalar JSON values, arbitrary field/header
// names, URLs and credentials never leave the local artifact through this view.
// Fixed diagnostic literals retain useful error evidence without error messages,
// stack paths, reflected credentials or application data.
func evidenceBody(encoded string, truncated bool) model.EvidenceBody {
	b := model.EvidenceBody{State: "missing", Truncated: truncated}
	if encoded == "" {
		return b
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxEvidenceBodyBytes) {
		b.State, b.Truncated = "size_limit", true
		return b
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		b.State = "invalid_base64"
		return b
	}
	b.CapturedBytes = len(data)
	if len(data) > maxEvidenceBodyBytes {
		b.State, b.Truncated = "size_limit", true
		return b
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		b.State = "binary_omitted"
		return b
	}
	b.State = "values_omitted"
	lower := strings.ToLower(string(data))
	for _, diagnostic := range diagnosticMarkers {
		if strings.Contains(lower, diagnostic.marker) {
			b.Diagnostics = append(b.Diagnostics, diagnostic.marker)
		}
	}
	// Never parse a partial JSON document as a complete body.
	if !truncated && json.Valid(data) {
		var v any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&v) == nil {
			budget := 128
			shape, ok := bodyShape(v, 0, &budget)
			if ok {
				out, _ := json.Marshal(shape)
				if len(out) <= 4096 {
					b.JSONShape = string(out)
				} else {
					b.State = "shape_limit"
				}
			} else {
				b.State = "shape_limit"
			}
		}
	}
	return b
}

func bodyShape(v any, depth int, budget *int) (any, bool) {
	*budget--
	if depth > 12 || *budget < 0 {
		return nil, false
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) > *budget {
			return nil, false
		}
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		// A list preserves duplicate anonymous fields without leaking their names.
		fields := make([]any, 0, len(keys))
		for _, key := range keys {
			name := "[field]"
			switch key {
			case "error", "errors", "message", "code", "status", "data", "items", "id", "count", "success", "detail", "type", "value", "name":
				name = key
			}
			child, ok := bodyShape(x[key], depth+1, budget)
			if !ok {
				return nil, false
			}
			fields = append(fields, map[string]any{"field": name, "shape": child})
		}
		return map[string]any{"object": fields}, true
	case []any:
		if len(x) > *budget {
			return nil, false
		}
		items := make([]any, 0, len(x))
		for _, item := range x {
			child, ok := bodyShape(item, depth+1, budget)
			if !ok {
				return nil, false
			}
			items = append(items, child)
		}
		return map[string]any{"array": items}, true
	case string:
		return "string", true
	case json.Number:
		return "number", true
	case bool:
		return "boolean", true
	default:
		return "null", true
	}
}

func evidenceRequest(r model.RequestData, source string, index int) *model.EvidenceRequest {
	e := &model.EvidenceRequest{Source: source, ExchangeIndex: index, Method: "unknown", HeaderNames: []string{}, Body: evidenceBody(r.BodyB64, r.BodyTruncated)}
	switch r.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "CONNECT", "TRACE":
		e.Method = r.Method
	}
	if len(r.Path) <= maxEvidenceBodyBytes {
		if u, err := url.Parse(r.Path); err == nil {
			for _, part := range strings.Split(u.Path, "/") {
				if part != "" {
					e.PathSegments++
				}
			}
		}
	}
	if len(r.Query) <= maxEvidenceBodyBytes {
		if q, err := url.ParseQuery(r.Query); err == nil {
			e.QueryParameters = len(q)
		}
	}
	// Include only known names; even custom header names can contain private data.
	for _, name := range []string{"authorization", "cookie", "content-type", "content-length", "accept", "origin"} {
		for key := range r.Headers {
			if strings.EqualFold(key, name) {
				e.HeaderNames = append(e.HeaderNames, name)
				break
			}
		}
	}
	return e
}

func evidenceResponse(ex model.Exchange, source string, index int) *model.EvidenceResponse {
	if ex.Response.Status < 100 || ex.Response.Status > 599 {
		return nil
	}
	r := &model.EvidenceResponse{Source: source, ExchangeIndex: index, Status: ex.Response.Status, DurationMs: ex.DurationMs, Body: evidenceBody(ex.Response.BodyB64, ex.Response.BodyTruncated)}
	if ex.Response.Headers != nil {
		n := len(ex.Response.Headers)
		r.HeaderCount = &n
		for k, values := range ex.Response.Headers {
			if strings.EqualFold(k, "Content-Type") && len(values) > 0 {
				r.ContentType = safeContentType(values[0])
				break
			}
		}
	}
	return r
}
