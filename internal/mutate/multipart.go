package mutate

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"math/rand"
	"mime"
	"mime/multipart"
	"net/textproto"
	"strings"

	"ffuuzz/internal/model"
)

// MultipartMutator performs semantic multipart/form-data mutations.
//
// Semantic operations rebuild a valid message. Lexical parser probes require
// AllowMalformed and preserve their deliberately inconsistent wire bytes.
type MultipartMutator struct {
	MaxURLLen      int
	MaxHdrLen      int
	MaxBodyLen     int
	EnabledOps     []string
	AllowMalformed bool
}

var allMultipartOps = []string{
	"filename_path",
	"filename_extension",
	"part_duplicate",
	"part_reorder",
	"part_content_type",
	"part_oversize",
	"boundary_rewrite",
	"boundary_mismatch",
	"content_disposition_injection",
}

type multipartPart struct {
	Header textproto.MIMEHeader
	Body   []byte
}

var malformedMultipartOps = []string{"boundary_mismatch", "content_disposition_injection"}

func (m *MultipartMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ops := resolveOps(m.EnabledOps, allMultipartOps)
	if m.EnabledOps == nil {
		ops = defaultOperators("multipart", operatorFeatures{malformedMultipart: m.AllowMalformed})
	}
	if r, stop := mutationGuard(ex, rng, intensity, ops, allMultipartOps); stop {
		return r
	}

	contentType := firstHeaderValue(
		ex.Request.Headers,
		"Content-Type",
	)

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil ||
		!strings.EqualFold(mediaType, "multipart/form-data") {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	boundary := params["boundary"]
	if boundary == "" {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !ok || len(body) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	parts, err := m.parseMultipart(body, boundary)
	if err != nil || len(parts) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	op := ops[rng.Intn(len(ops))]
	if (op == "boundary_mismatch" || op == "content_disposition_injection") && !m.AllowMalformed {
		return mutationOutcome(ex, MutationSkipped, "malformed_multipart_disabled")
	}
	mode := "semantic"
	if op == "boundary_mismatch" || op == "content_disposition_injection" {
		mode = "malformed"
	}
	originalBoundary := boundary

	changed := false

	switch op {
	case "filename_path":
		changed = m.mutateFilenamePath(parts, rng)

	case "filename_extension":
		changed = m.mutateFilenameExtension(parts, rng)

	case "part_duplicate":
		changed = m.duplicatePart(&parts, rng)

	case "part_reorder":
		changed = m.reorderParts(parts, rng)

	case "part_content_type":
		changed = m.mutatePartContentType(parts, rng)

	case "part_oversize":
		changed = m.oversizePart(parts, boundary, rng)
	case "boundary_rewrite":
		boundary = "ffuuzz_" + randomAlphaNum(rng, 24)
		changed = true
	case "boundary_mismatch":
		out := cloneExchange(ex)
		params["boundary"] = "ffuuzz_" + randomAlphaNum(rng, 24)
		setHeader(out.Request.Headers, "Content-Type", mime.FormatMediaType(mediaType, params))
		return finishMutation(ex, out, "multipart", op, mode, m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
	case "content_disposition_injection":
		candidates := filenamePartIndexes(parts)
		if len(candidates) == 0 {
			return mutationOutcome(ex, MutationSkipped, "no_filename_parts")
		}
		i := candidates[rng.Intn(len(candidates))]
		parts[i].Header.Set("Content-Disposition", parts[i].Header.Get("Content-Disposition")+"\r\nX-FFuuzz-Probe: injected")
		changed = true
	}

	if !changed {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	mutated, err := serializeMultipart(parts, boundary)
	if err != nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	// Multipart must never be blindly truncated after serialization because
	// that can remove the closing delimiter and turn a semantic mutation into
	// an unrelated malformed-body test.
	if len(mutated) > bodyBudget(m.MaxBodyLen) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	if bytes.Equal(body, mutated) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	// Defensive round-trip validation.
	if _, err := m.parseMultipart(mutated, boundary); err != nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}

	original := ex
	ex = cloneExchange(ex)
	ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(mutated)
	deleteHeader(ex.Request.Headers, "Content-Length")
	ex.Request.BodyTruncated = false
	if boundary != originalBoundary {
		params["boundary"] = boundary
		setHeader(ex.Request.Headers, "Content-Type", mime.FormatMediaType(mediaType, params))
	}

	// We intentionally preserve the original boundary, so Content-Type does
	// not need to change. Rebuilding it through mime.FormatMediaType would
	// unnecessarily alter lexical representation of the request header.

	return finishMutation(original, ex, "multipart", op, mode, m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}

func (m *MultipartMutator) parseMultipart(
	body []byte,
	boundary string,
) ([]multipartPart, error) {
	reader := multipart.NewReader(
		bytes.NewReader(body),
		boundary,
	)

	var result []multipartPart
	total := 0

	for {
		p, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		// Limit reads instead of calling unrestricted io.ReadAll. The extra
		// byte lets us detect that the configured body budget was exceeded.
		limit := int64(m.MaxBodyLen)
		if limit <= 0 {
			limit = int64(len(body)) + 1
		}

		remaining := limit - int64(total)
		if remaining <= 0 {
			return nil, errMultipartBudgetExceeded
		}

		data, err := io.ReadAll(
			io.LimitReader(p, remaining+1),
		)
		if err != nil {
			return nil, err
		}

		if int64(len(data)) > remaining {
			return nil, errMultipartBudgetExceeded
		}

		total += len(data)

		if len(result) >= 1024 {
			return nil, errMultipartBudgetExceeded
		}

		result = append(result, multipartPart{
			Header: cloneMIMEHeader(p.Header),
			Body:   append([]byte(nil), data...),
		})
	}

	return result, nil
}

func serializeMultipart(
	parts []multipartPart,
	boundary string,
) ([]byte, error) {
	var out bytes.Buffer

	writer := multipart.NewWriter(&out)

	if err := writer.SetBoundary(boundary); err != nil {
		return nil, err
	}

	for _, part := range parts {
		header := cloneMIMEHeader(part.Header)

		pw, err := writer.CreatePart(header)
		if err != nil {
			return nil, err
		}

		if _, err := pw.Write(part.Body); err != nil {
			return nil, err
		}
	}

	if err := writer.Close(); err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

// mutateFilenamePath changes one existing filename parameter.
//
// It does not hand-edit Content-Disposition with strings.Split(";"), because
// quoted parameter values may legally contain characters that make such
// parsing ambiguous.
func (m *MultipartMutator) mutateFilenamePath(
	parts []multipartPart,
	rng *rand.Rand,
) bool {
	candidates := filenamePartIndexes(parts)
	if len(candidates) == 0 {
		return false
	}

	index := candidates[rng.Intn(len(candidates))]
	part := &parts[index]

	cd := part.Header.Get("Content-Disposition")

	disposition, params, err := mime.ParseMediaType(cd)
	if err != nil {
		return false
	}
	params["filename"] = "../../ffuuzz/" + params["filename"]
	part.Header.Set("Content-Disposition", mime.FormatMediaType(disposition, params))
	return true
}

var errMultipartBudgetExceeded = errors.New("multipart body budget exceeded")

func cloneMIMEHeader(h textproto.MIMEHeader) textproto.MIMEHeader {
	result := make(textproto.MIMEHeader, len(h))
	for k, values := range h {
		result[k] = append([]string(nil), values...)
	}
	return result
}

func filenamePartIndexes(parts []multipartPart) []int {
	var result []int
	for i, part := range parts {
		_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if err == nil && params["filename"] != "" {
			result = append(result, i)
		}
	}
	return result
}

func (m *MultipartMutator) mutateFilenameExtension(parts []multipartPart, rng *rand.Rand) bool {
	indexes := filenamePartIndexes(parts)
	if len(indexes) == 0 {
		return false
	}
	part := &parts[indexes[rng.Intn(len(indexes))]]
	disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return false
	}
	params["filename"] += ".php.jpg"
	part.Header.Set("Content-Disposition", mime.FormatMediaType(disposition, params))
	return true
}

func (m *MultipartMutator) duplicatePart(parts *[]multipartPart, rng *rand.Rand) bool {
	i := rng.Intn(len(*parts))
	part := (*parts)[i]
	part.Header = cloneMIMEHeader(part.Header)
	part.Body = append([]byte(nil), part.Body...)
	*parts = append(*parts, part)
	return true
}

func (m *MultipartMutator) reorderParts(parts []multipartPart, rng *rand.Rand) bool {
	if len(parts) < 2 {
		return false
	}
	i := rng.Intn(len(parts) - 1)
	parts[i], parts[i+1] = parts[i+1], parts[i]
	return true
}

func (m *MultipartMutator) mutatePartContentType(parts []multipartPart, rng *rand.Rand) bool {
	part := &parts[rng.Intn(len(parts))]
	types := []string{"application/octet-stream", "text/plain", "image/jpeg"}
	current := part.Header.Get("Content-Type")
	var choices []string
	for _, typ := range types {
		if typ != current {
			choices = append(choices, typ)
		}
	}
	part.Header.Set("Content-Type", choices[rng.Intn(len(choices))])
	return true
}

func (m *MultipartMutator) oversizePart(parts []multipartPart, boundary string, rng *rand.Rand) bool {
	body, err := serializeMultipart(parts, boundary)
	if err != nil {
		return false
	}
	remaining := bodyBudget(m.MaxBodyLen) - len(body)
	if remaining <= 0 {
		return false
	}
	growth := min(remaining, 256+rng.Intn(768))
	part := &parts[rng.Intn(len(parts))]
	part.Body = append(part.Body, bytes.Repeat([]byte("A"), growth)...)
	return true
}
