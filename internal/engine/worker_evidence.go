package engine

import (
	"encoding/base64"
	"fmt"
	"slices"
	"sort"
	"strings"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

// extractMutationPayload returns a bounded fallback when a request diff is unavailable.
// It prefers decoded body bytes, then query parameters.
func extractMutationPayload(ex model.Exchange, maxLen int) string {
	// Try body first
	if ex.Request.BodyB64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
		if err == nil && len(decoded) > 0 {
			if len(decoded) > maxLen {
				return string(decoded[:maxLen])
			}
			return string(decoded)
		}
	}

	// Try query parameters
	if ex.Request.Query != "" {
		if len(ex.Request.Query) > maxLen {
			return ex.Request.Query[:maxLen]
		}
		return ex.Request.Query
	}

	return ""
}

// buildMutationPayload returns a compact human-readable diff between the
// original and mutated request, truncated to maxLen bytes. The output lists
// only the fields that actually changed, so the displayed payload aligns
// with the operator chain attributed to the finding.
func buildMutationPayload(orig, mutated model.RequestData, maxLen int) string {
	var parts []string
	if orig.Method != mutated.Method {
		parts = append(parts, fmt.Sprintf("method: %q -> %q", orig.Method, mutated.Method))
	}
	if orig.Path != mutated.Path {
		parts = append(parts, fmt.Sprintf("path: %q -> %q", orig.Path, mutated.Path))
	}
	if orig.Query != mutated.Query {
		parts = append(parts, fmt.Sprintf("query: %q -> %q", orig.Query, mutated.Query))
	}
	if orig.BodyB64 != mutated.BodyB64 {
		// The display needs only a prefix; full bodies remain in the artifact.
		parts = append(parts, fmt.Sprintf("body: %q -> %q", mutationBodyPreview(orig.BodyB64), mutationBodyPreview(mutated.BodyB64)))
	}
	headerDiffs := diffHeaders(orig.Headers, mutated.Headers)
	parts = append(parts, headerDiffs...)

	if len(parts) == 0 {
		// No detectable change in the request fields we track. Fall back to
		// the post-mutation snapshot so the user still sees something useful
		// (this can happen for primitive operators that mutate response
		// expectations but not the request).
		return extractMutationPayload(model.Exchange{Request: mutated}, maxLen)
	}

	s := strings.Join(parts, "; ")
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return s
}

// Decode one byte past the display limit to preserve the existing ellipsis.
// CR/LF are ignored by standard base64; invalid input retains its decoded prefix.
func mutationBodyPreview(encoded string) string {
	const previewBytes = 80
	var prefix [108]byte // 4 * ceil((previewBytes + 1) / 3)
	n := 0
	for i := 0; i < len(encoded) && n < len(prefix); i++ {
		if encoded[i] != '\r' && encoded[i] != '\n' {
			prefix[n] = encoded[i]
			n++
		}
	}
	var decoded [81]byte
	n, _ = base64.StdEncoding.Decode(decoded[:], prefix[:n])
	return truncString(string(decoded[:n]), previewBytes)
}

// truncString returns at most n bytes of s, marking truncation with an
// ellipsis so the diff stays readable.
func truncString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\u2026"
}

// diffHeaders enumerates header-level changes between the original and
// mutated request, sorting keys for deterministic output.
func diffHeaders(orig, mutated map[string][]string) []string {
	keys := make(map[string]struct{}, len(orig)+len(mutated))
	for k := range orig {
		keys[k] = struct{}{}
	}
	for k := range mutated {
		keys[k] = struct{}{}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	var out []string
	for _, k := range sorted {
		ov, oOK := orig[k]
		mv, mOK := mutated[k]
		switch {
		case !oOK && mOK:
			out = append(out, fmt.Sprintf("+%s: %v", k, mv))
		case oOK && !mOK:
			out = append(out, fmt.Sprintf("-%s: %v", k, ov))
		case oOK && mOK && !slices.Equal(ov, mv):
			out = append(out, fmt.Sprintf("~%s: %v -> %v", k, ov, mv))
		}
	}
	return out
}

// buildResponseData stores the leading response window using the shared encoder.
func buildResponseData(result replayer.ExchangeResult) model.ResponseData {
	return buildResponseDataAround(result, -1)
}

// maxArtifactBodySize bounds the size of any single response body stored in
// an artifact. 64 KiB is enough for almost any HTML/JSON error page while
// keeping artifact files small enough to ship and reload quickly.
const maxArtifactBodySize = 64 * 1024

// buildResponseDataAround behaves like buildResponseData but, when the body
// exceeds maxArtifactBodySize, picks a window centered on aroundOffset so the
// regex match (or any other interesting offset) is preserved.  Pass a
// negative aroundOffset to get the default head-truncation behaviour.
func buildResponseDataAround(result replayer.ExchangeResult, aroundOffset int) model.ResponseData {
	resp := model.ResponseData{
		Status:        result.StatusCode,
		BodyTruncated: result.BodyTruncated,
	}
	if result.RespHeaders != nil {
		resp.Headers = make(map[string][]string, len(result.RespHeaders))
		for k, v := range result.RespHeaders {
			resp.Headers[k] = v
		}
	}
	if len(result.RespBody) == 0 {
		return resp
	}
	body := result.RespBody
	if len(body) <= maxArtifactBodySize {
		resp.BodyB64 = base64.StdEncoding.EncodeToString(body)
		return resp
	}

	if aroundOffset < 0 {
		body = body[:maxArtifactBodySize]
		resp.BodyTruncated = true
		resp.BodyB64 = base64.StdEncoding.EncodeToString(body)
		return resp
	}

	// Center a maxArtifactBodySize window on aroundOffset, clamping to body
	// boundaries.
	half := maxArtifactBodySize / 2
	start := aroundOffset - half
	if start < 0 {
		start = 0
	}
	end := start + maxArtifactBodySize
	if end > len(result.RespBody) {
		end = len(result.RespBody)
		start = end - maxArtifactBodySize
		if start < 0 {
			start = 0
		}
	}
	resp.BodyTruncated = true
	resp.BodyB64 = base64.StdEncoding.EncodeToString(result.RespBody[start:end])
	return resp
}
