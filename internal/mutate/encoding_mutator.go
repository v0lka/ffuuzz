package mutate

import (
	"bytes"
	"math/rand"
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"

	"ffuuzz/internal/model"
)

// EncodingMutator operates on wire bytes, not on JSON strings that json.Marshal
// would repair to U+FFFD. The malformed-body operators are intentionally lexical
type EncodingMutator struct {
	MaxHdrLen      int
	MaxBodyLen     int
	MaxURLLen      int
	EnabledOps     []string
	AllowMalformed bool
}

var allEncodingOps = []string{"double_url", "mixed_utf8_utf16", "overlong_utf8", "null_raw", "null_percent", "null_double_percent", "null_utf16"}

var malformedEncodingOps = []string{"mixed_utf8_utf16", "overlong_utf8", "null_raw", "null_utf16"}

func (m *EncodingMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ops := resolveOps(m.EnabledOps, allEncodingOps)
	if m.EnabledOps == nil {
		ops = defaultOperators("encoding", operatorFeatures{malformedEncoding: m.AllowMalformed})
	}
	if r, stop := mutationGuard(ex, rng, intensity, ops, allEncodingOps); stop {
		return r
	}
	for _, op := range ops {
		if slices.Contains(malformedEncodingOps, op) && !m.AllowMalformed {
			return mutationOutcome(ex, MutationSkipped, "malformed_encoding_disabled")
		}
	}
	return checkedMutation(ex, m.mutate(ex, rng, ops), m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}

func (m *EncodingMutator) mutate(ex model.Exchange, rng *rand.Rand, ops []string) MutationResult {
	op := ops[rng.Intn(len(ops))]
	// URL layers are constructed directly in RawQuery, never re-escaped by Values.Encode.
	if (op == "double_url" || op == "null_percent" || op == "null_double_percent") && ex.Request.Query != "" {
		if _, err := rawParams(ex.Request.Query); err != nil {
			return mutationOutcome(ex, MutationGenerationError, "invalid_query_encoding")
		}
		parts := strings.Split(ex.Request.Query, "&")
		idx := rng.Intn(len(parts))
		k, v, has := strings.Cut(parts[idx], "=")
		if !has {
			v = ""
		}
		switch op {
		case "double_url":
			decoded, e := url.QueryUnescape(v)
			if e != nil {
				decoded = v
			}
			v = url.QueryEscape(url.QueryEscape(decoded + "/ffz"))
		case "null_percent":
			v += "%00"
		case "null_double_percent":
			v += "%2500"
		}
		parts[idx] = k + "=" + v
		out := cloneExchange(ex)
		out.Request.Query = strings.Join(parts, "&")
		limit := urlBudget(m.MaxURLLen)
		if len(out.Request.Path)+1+len(out.Request.Query) > limit {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		return describeMutation(ex, out, "encoding", op, "encoded")
	}
	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !ok || len(body) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	var out []byte
	switch op {
	case "double_url":
		out = []byte(url.QueryEscape(url.QueryEscape(string(body) + "/ffz")))
	case "mixed_utf8_utf16":
		// Keep a UTF-8 prefix and encode a bounded suffix as UTF-16LE with BOM.
		cut := len(body) / 2
		units := utf16.Encode([]rune(string(body[cut:])))
		out = append(append([]byte(nil), body[:cut]...), 0xff, 0xfe)
		for _, u := range units {
			out = append(out, byte(u), byte(u>>8))
		}
	case "overlong_utf8":
		out = append([]byte(nil), body...)
		idx := -1
		for i, b := range body {
			if b < 0x80 {
				idx = i
				break
			}
		}
		if idx < 0 {
			out = append(out, 0xc0, 0x80)
		} else {
			b := body[idx]
			out = append(append(append([]byte(nil), body[:idx]...), 0xc0|(b>>6), 0x80|(b&0x3f)), body[idx+1:]...)
		}
	case "null_raw", "null_percent", "null_double_percent", "null_utf16":
		insert := []byte{0}
		switch op {
		case "null_percent":
			insert = []byte("%00")
		case "null_double_percent":
			insert = []byte("%2500")
		case "null_utf16":
			insert = []byte{0, 0}
		}
		pos := rng.Intn(len(body) + 1)
		out = bytes.Join([][]byte{body[:pos], insert, body[pos:]}, nil)
	default:
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	return bodyMutation(ex, body, out, "encoding", op, "raw", m.MaxBodyLen)
}
