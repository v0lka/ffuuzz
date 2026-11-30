package operations

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"

	"ffuuzz/internal/model"
)

// MCP is a model-facing interface, so raw HTTP bodies and payload snippets are
// omitted by default. Unknown header values are private; only protocol metadata
// is allowlisted. Exact unredacted replay remains in the existing local store.
func SanitizeJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	// Direct detail projections follow the same policy as nested findings.
	switch value.(type) {
	case model.FindingDetails, *model.FindingDetails:
		v = redactFindingDetails(v)
	case model.LLMRootCause, *model.LLMRootCause:
		v = redactRootCause(v)
	}
	sanitize(v, 0)
	return json.Marshal(v)
}
func sanitize(v any, depth int) {
	if depth > 64 {
		// Fail closed: no subtree beyond the inspection limit may pass through.
		switch x := v.(type) {
		case map[string]any:
			for k := range x {
				delete(x, k)
			}
		case []any:
			for i := range x {
				x[i] = nil
			}
		}
		return
	}
	switch x := v.(type) {
	case []any:
		for _, child := range x {
			sanitize(child, depth+1)
		}
	case map[string]any:
		for k, child := range x {
			low := strings.ToLower(k)
			// Replay metadata can contain private values under ordinary field names.
			if privateReplayMetadata(low) {
				delete(x, k)
				continue
			}
			if low == "anomaly" || low == "formal_anomaly_config" {
				x[k] = redactAnomalyConfig(child)
				continue
			}
			// New finding fields stay private until explicitly admitted to the view.
			if low == "details" || low == "formal_details" {
				x[k] = redactFindingDetails(child)
				sanitize(x[k], depth+1)
				continue
			}
			// Dashboard series stay in REST/SSE; MCP status retains bounded counters.
			if low == "visualization" {
				delete(x, k)
				continue
			}
			if secretKey(low) || low == "mutation_payload" || low == "old_value" || low == "new_value" || low == "match_snippet" || low == "connection_error" || low == "original_value" || low == "recorded_value" || low == "serialized_value" {
				x[k] = "[redacted]"
				continue
			}
			if low == "body_b64" || low == "response_snippet_b64" {
				delete(x, k)
				continue
			}
			if low == "headers" {
				if h, ok := child.(map[string]any); ok {
					for name := range h {
						switch strings.ToLower(name) {
						case "content-type", "content-length", "cache-control", "x-frame-options", "x-content-type-options", "strict-transport-security":
						default:
							h[name] = []any{"[redacted]"}
						}
					}
				}
				continue
			}
			if low == "query" {
				// Opaque query values can look like names, including base64 padding.
				if child != "" {
					x[k] = "[redacted]"
				}
				continue
			}
			// Tokens and personal data may be embedded in path segments, even in templates.
			if low == "path" || low == "endpoint" || low == "target_path" || low == "full_path" || low == "path_template" {
				if raw, ok := child.(string); ok {
					x[k] = structuralPath(raw)
				}
				continue
			}
			if low == "segment" {
				if child != "" {
					x[k] = "[segment]"
				}
				continue
			}
			if low == "base_url" || low == "target_url" || low == "url" || low == "redirect_location" || low == "redirect_input" {
				if raw, ok := child.(string); ok {
					u, err := url.Parse(raw)
					if err != nil || u.Opaque != "" || (u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") {
						x[k] = "[redacted]"
					} else {
						u.User = nil
						u.RawQuery = ""
						u.Fragment = ""
						u.RawPath = ""
						u.Path = structuralPath(u.Path)
						x[k] = u.String()
					}
				}
				continue
			}
			// Root-cause prose remains private; bounded citations retain their shape.
			if low == "root_cause" {
				x[k] = redactRootCause(child)
				continue
			}
			if low == "llm_analysis" {
				if m, ok := child.(map[string]any); ok {
					for name := range m {
						switch name {
						case "root_cause":
							m[name] = redactRootCause(m[name])
						case "severity", "confidence", "analyzed_at", "model_used":
						default:
							m[name] = "[redacted]"
						}
					}
				}
				continue
			}
			if text, ok := child.(string); ok && len(text) > 2048 {
				x[k] = text[:2048] + "[truncated]"
			}
			sanitize(x[k], depth+1)
		}
	}
}

// structuralPath preserves bounded route depth without revealing literal segments.
func structuralPath(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	segments := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if len(segments) == 0 {
		return "/"
	}
	return strings.Repeat("/[segment]", min(len(segments), 64))
}
func secretKey(k string) bool {
	return strings.Contains(k, "password") || strings.Contains(k, "secret") || strings.Contains(k, "token") || strings.Contains(k, "api_key") || k == "authorization" || k == "proxy-authorization" || k == "cookie" || k == "cookies" || k == "set-cookie" || k == "auth_hmac_key" || k == "auth_confusion_key"
}
func SanitizeFinding(f model.Finding) (model.Finding, error) {
	data, err := SanitizeJSON(f)
	if err != nil {
		return f, err
	}
	var out model.Finding
	err = json.Unmarshal(data, &out)
	return out, err
}
