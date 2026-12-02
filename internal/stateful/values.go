package stateful

import (
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

type value struct {
	ref    model.ValueRef
	scalar scalar
}

// Parse only bounded, complete data; malformed recordings never create bindings.
func decodeBody(encoded string, truncated bool) ([]byte, error) {
	if truncated || len(encoded) > base64.StdEncoding.EncodedLen(maxBody) {
		return nil, errData
	}
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(b) > maxBody {
		return nil, errData
	}
	return b, nil
}

// Duplicate header spellings or values are deliberately ineligible for inference.
func singleHeader(headers map[string][]string, key string) (string, bool) {
	var result string
	found := false
	for k, vs := range headers {
		if strings.EqualFold(k, key) {
			if found || len(vs) != 1 || len(vs[0]) > maxValue {
				return "", false
			}
			found, result = true, vs[0]
		}
	}
	return result, found
}

func mediaType(headers map[string][]string) string {
	h, ok := singleHeader(headers, "Content-Type")
	if !ok {
		return ""
	}
	t, _, _ := mime.ParseMediaType(h)
	return strings.ToLower(t)
}

func isJSON(headers map[string][]string) bool {
	t := mediaType(headers)
	return t == "application/json" || strings.HasSuffix(t, "+json")
}

// Restrict automatic sources to identifiers and explicit token fields.
func identityName(name string) (identity, token bool) {
	n := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	token = n == "token" || n == "accesstoken" || n == "refreshtoken" || n == "csrftoken" || n == "xsrftoken" || n == "csrf" || n == "nonce" || n == "sessiontoken"
	identity = n == "id" || n == "uuid" || strings.HasSuffix(name, "Id") || strings.HasSuffix(strings.ToLower(name), "_id")
	return
}

func useful(s string) bool {
	if len(s) < 2 || len(s) > maxValue || !strings.EqualFold(strings.TrimSpace(s), s) {
		return false
	}
	switch strings.ToLower(s) {
	case "null", "true", "false", "ok", "success", "error", "none":
		return false
	}
	return !strings.ContainsAny(s, "\x00\r\n")
}

// Entropy is an inference concern; a valid live identifier may become one digit.
func usableFresh(s string) bool {
	return len(s) > 0 && len(s) <= maxValue && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}

// Read successful producers without treating an ordinary GET echo as creation.
func responseValues(method string, response model.ResponseData) []value {
	if response.Status < 200 || response.Status >= 300 || response.BodyTruncated {
		return nil
	}
	var out []value
	if isJSON(response.Headers) {
		body, err := decodeBody(response.BodyB64, false)
		if err == nil {
			fields, err := jsonScalars(body)
			if err == nil {
				for _, s := range fields {
					id, token := identityName(s.name)
					creates := method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch
					if useful(s.value) && (token || id && creates) {
						out = append(out, value{ref: model.ValueRef{Location: "json", Key: s.ref}, scalar: s})
					}
				}
			}
		}
	}
	for _, name := range []string{"X-CSRF-Token", "X-XSRF-Token", "X-Auth-Token"} {
		if s, ok := singleHeader(response.Headers, name); ok && useful(s) {
			out = append(out, value{ref: model.ValueRef{Location: "header", Key: name}, scalar: scalar{value: s}})
		}
	}
	// Only a root-relative Location is usable without trusting another origin.
	if s, ok := singleHeader(response.Headers, "Location"); ok {
		if u, err := url.Parse(s); err == nil && !u.IsAbs() && u.Host == "" && strings.HasPrefix(u.Path, "/") && u.RawQuery == "" && u.Fragment == "" {
			parts := strings.Split(u.EscapedPath(), "/")
			i := len(parts) - 1
			if v, err := url.PathUnescape(parts[i]); err == nil && useful(v) {
				out = append(out, value{ref: model.ValueRef{Location: "location", Index: i}, scalar: scalar{value: v}})
			}
		}
	}
	if len(out) > 64 {
		return nil
	}
	return out
}

// Preserve raw query/form spelling, order, and delimiters when replacing one value.
func encodedValues(raw, location string) []value {
	if len(raw) > maxBody {
		return nil
	}
	parts := strings.Split(raw, "&")
	if len(parts) > maxScalars {
		return nil
	}
	var out []value
	seen := make(map[string]bool)
	duplicate := make(map[string]bool)
	offset := 0
	for _, part := range parts {
		key, val, hasValue := strings.Cut(part, "=")
		k, ke := url.QueryUnescape(key)
		v, ve := url.QueryUnescape(val)
		if ke != nil || ve != nil || strings.Contains(part, ";") {
			return nil
		}
		if seen[k] {
			duplicate[k] = true
		}
		seen[k] = true
		if hasValue {
			out = append(out, value{ref: model.ValueRef{Location: location, Key: k}, scalar: scalar{value: v, start: offset + len(key) + 1, end: offset + len(part)}})
		}
		offset += len(part) + 1
	}
	result := out[:0]
	for _, v := range out {
		if !duplicate[v.ref.Key] {
			result = append(result, v)
		}
	}
	return result
}

// Enumerate exact scalar consumers; cookies remain the HTTP cookie jar's job.
func requestValues(req model.RequestData) []value {
	var out []value
	if len(req.Path) <= maxBody {
		parts := strings.Split(req.Path, "/")
		if len(parts) <= maxScalars {
			for i, p := range parts {
				if v, err := url.PathUnescape(p); err == nil && v != "" && i > 0 {
					out = append(out, value{ref: model.ValueRef{Location: "path", Index: i}, scalar: scalar{value: v}})
				}
			}
		}
	}
	out = append(out, encodedValues(req.Query, "query")...)
	// Sort headers to keep bindings and saved artifact hashes deterministic.
	keys := make([]string, 0, len(req.Headers))
	for k := range req.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lower := strings.ToLower(k)
		if lower != "authorization" && lower != "x-csrf-token" && lower != "x-xsrf-token" && lower != "x-auth-token" && lower != "x-api-key" {
			continue
		}
		if v, ok := singleHeader(req.Headers, k); ok {
			prefix := ""
			if lower == "authorization" {
				if !strings.HasPrefix(v, "Bearer ") {
					continue
				}
				prefix, v = "Bearer ", strings.TrimPrefix(v, "Bearer ")
			}
			out = append(out, value{ref: model.ValueRef{Location: "header", Key: k, Prefix: prefix}, scalar: scalar{value: v}})
		}
	}
	if b, err := decodeBody(req.BodyB64, req.BodyTruncated); err == nil {
		if isJSON(req.Headers) {
			if fields, err := jsonScalars(b); err == nil {
				for _, s := range fields {
					out = append(out, value{ref: model.ValueRef{Location: "json", Key: s.ref}, scalar: s})
				}
			}
		} else if mediaType(req.Headers) == "application/x-www-form-urlencoded" {
			out = append(out, encodedValues(string(b), "form")...)
		}
	}
	return out
}
