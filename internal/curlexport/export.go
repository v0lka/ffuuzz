// Package curlexport renders one stored HTTP request as a POSIX shell command.
package curlexport

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"

	"ffuuzz/internal/httputil"
	"ffuuzz/internal/model"
)

const maxBodyBytes = 8 << 20
const maxInlineBodyBytes = 8 << 10

// Export describes a single request, not a login flow or an anomaly assertion.
type Export struct {
	RequestID   string     `json:"request_id"`
	Shell       string     `json:"shell"`
	Command     string     `json:"command"`
	Limitations []string   `json:"limitations,omitempty"`
	Files       []BodyFile `json:"files,omitempty"`
}

// Files are returned in the API response; export never writes to the server.
type BodyFile struct {
	Name       string `json:"name"`
	ContentB64 string `json:"content_b64"`
}

// UnsupportedError means the stored request cannot be faithfully rendered.
type UnsupportedError struct{ Reason string }

func (e *UnsupportedError) Error() string { return e.Reason }

func unsupported(reason string) error { return &UnsupportedError{Reason: reason} }

// Render preserves raw path/query, repeated headers and decoded body bytes.
// It does not run the command, expand variables, or follow redirects.
func Render(baseURL string, ex model.Exchange) (Export, error) {
	out := Export{RequestID: ex.RequestID, Shell: "posix"}
	req := ex.Request
	if req.BodyTruncated {
		return out, unsupported("request body is truncated")
	}
	if req.HTTP1Framing != "" {
		return out, unsupported("malformed HTTP/1.1 framing requires the FFUUZZ replayer")
	}
	if req.Method == "" || !httpguts.ValidHeaderFieldName(req.Method) {
		return out, unsupported("request method is invalid")
	}
	if _, err := httputil.TargetPrefix(baseURL); err != nil {
		return out, unsupported("target must be an HTTP(S) base URL without credentials, query or fragment")
	}
	if !strings.HasPrefix(req.Path, "/") || strings.ContainsAny(req.Path, "?#\r\n\x00") || strings.ContainsAny(req.Query, "#\r\n\x00") {
		return out, unsupported("request path or query is invalid")
	}
	fullURL := httputil.RequestURL(baseURL, req.Path, req.Query, req.ForceQuery)
	parsedURL, err := url.Parse(fullURL)
	if err != nil || len(fullURL) > 64<<10 {
		return out, unsupported("request URL is invalid or too large")
	}
	unresolvedURLVariables := strings.Contains(fullURL, "{{")
	// Match net/http escaping while retaining valid RawPath, RawQuery and ForceQuery.
	fullURL = parsedURL.String()
	if len(fullURL) > 64<<10 {
		return out, unsupported("request URL is invalid or too large")
	}
	if len(req.BodyB64) > base64.StdEncoding.EncodedLen(maxBodyBytes) {
		return out, unsupported("request body exceeds the export limit")
	}
	body, err := base64.StdEncoding.DecodeString(req.BodyB64)
	if err != nil || len(body) > maxBodyBytes {
		return out, unsupported("request body is invalid base64 or too large")
	}
	args := []string{"curl", "--disable", "--globoff", "--path-as-is", "--http1.1", "--request", quote(req.Method)}
	keys := make([]string, 0, len(req.Headers))
	for k := range req.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	present := make(map[string]bool)
	headerBytes := 0
	for _, k := range keys {
		if !httpguts.ValidHeaderFieldName(k) {
			return out, unsupported("request contains an invalid header name")
		}
		lower := strings.ToLower(k)
		for _, v := range req.Headers[k] {
			headerBytes += len(k) + len(v) + 4
			if !httpguts.ValidHeaderFieldValue(v) || strings.IndexByte(v, 0) >= 0 || headerBytes > 64<<10 {
				return out, unsupported("request contains an invalid or oversized header")
			}
			if lower == "content-length" {
				n, err := strconv.Atoi(v)
				if err != nil || n != len(body) || present[lower] {
					return out, unsupported("conflicting Content-Length requires the FFUUZZ replayer")
				}
			}
			if lower == "transfer-encoding" {
				return out, unsupported("explicit Transfer-Encoding cannot preserve wire framing in cURL")
			}
			present[lower] = true
			header := k + ": " + v
			if v == "" {
				header = k + ";" // curl's semicolon syntax sends an empty header.
			}
			args = append(args, "--header", quote(header))
		}
	}
	// Prevent curl from introducing headers absent from the captured request.
	for _, k := range []string{"Accept", "User-Agent", "Expect"} {
		if !present[strings.ToLower(k)] {
			args = append(args, "--header", quote(k+":"))
		}
	}
	if len(body) > 0 && !present["content-type"] {
		args = append(args, "--header", quote("Content-Type:"))
	}
	if len(body) > 0 {
		if len(body) <= maxInlineBodyBytes {
			args = append(args, "--data-binary", "@-")
		} else {
			args = append(args, "--data-binary", "@ffuuzz-request-body.bin")
			out.Files = []BodyFile{{Name: "ffuuzz-request-body.bin", ContentB64: req.BodyB64}}
			out.Limitations = append(out.Limitations, "decode files[0].content_b64 and save as ffuuzz-request-body.bin before running the command")
		}
	}
	args = append(args, "--url", quote(fullURL))
	out.Command = strings.Join(args, " ")
	if len(body) > 0 && len(body) <= maxInlineBodyBytes {
		var encoded strings.Builder
		encoded.Grow(len(body) * 5)
		for _, b := range body {
			fmt.Fprintf(&encoded, "\\0%03o", b)
		}
		// POSIX printf %b accepts \0ddd; shell quoting prevents command expansion.
		// A pipeline avoids shell variables, which cannot store NUL bytes.
		out.Command = "printf '%b' " + quote(encoded.String()) + " | " + out.Command
	}
	if unresolvedURLVariables || strings.Contains(string(body), "{{") {
		out.Limitations = append(out.Limitations, "unresolved replay variables are exported literally")
	}
	for _, values := range req.Headers {
		for _, v := range values {
			if strings.Contains(v, "{{") {
				out.Limitations = append(out.Limitations, "unresolved header variables are exported literally")
				break
			}
		}
	}
	return out, nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
