package mutate

import (
	"math"
	"math/rand"
	"net/url"
	"strings"

	"ffuuzz/internal/model"
)

// reservedChars are URI-significant characters for injection testing.
var reservedChars = []string{":", "/", "?", "#", "[", "]", "@", "!", "$", "&", "'", "(", ")", "*", "+", ",", ";", "="}

// invalidPercentEncodings are malformed percent-encoded sequences.
var invalidPercentEncodings = []string{"%", "%0", "%ZZ", "%0G", "%G0", "%%41", "%2541"}

// URIMutator applies mutations to URL path and query parameters.
type URIMutator struct {
	MaxURLLen      int
	EnabledOps     []string // nil or empty = all enabled
	AllowMalformed bool     // explicitly enables invalid percent escapes in RawQuery
}

func (m *URIMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ex = cloneExchange(ex)
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "disabled_or_missing_rng"}
	}
	if uriTargetLength(ex) > m.urlBudget() {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "input_exceeds_url_budget"}
	}
	ops := resolveOps(m.EnabledOps, allURIOps)
	if len(ops) == 0 {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "no_enabled_operators"}
	}
	original := ex

	opName := "uri:" + ops[rng.Intn(len(ops))]

	switch opName {
	case "uri:path_segment":
		ex = m.mutatePathSegments(ex, rng)
	case "uri:query_param":
		ex = m.mutateQueryParams(ex, rng)
	case "uri:reserved_inject":
		ex = m.injectReservedChars(ex, rng)
	case "uri:percent_encoding":
		ex = m.injectInvalidEncoding(ex, rng)
	case "uri:slash_manipulation":
		ex = m.slashManipulation(ex, rng)
	case "uri:long_value":
		ex = m.longValue(ex, rng)
	default:
		return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "unknown_uri_operator"}
	}

	if ex.Request.Path == original.Request.Path && ex.Request.Query == original.Request.Query {
		return MutationResult{Exchange: original, Status: MutationNoOp, Reason: "request_unchanged"}
	}
	if uriTargetLength(ex) > m.urlBudget() {
		return MutationResult{Exchange: original, Status: MutationSkipped, Reason: "url_budget_exceeded"}
	}
	if ex.Request.Path == "" || !strings.HasPrefix(ex.Request.Path, "/") {
		return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "invalid_origin_form_path"}
	}
	u, err := url.Parse("http://fixture.invalid" + ex.Request.Path)
	if err != nil || u.RawQuery != "" || u.Fragment != "" {
		return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "invalid_encoded_path"}
	}
	mode := "semantic"
	if m.AllowMalformed && opName == "uri:percent_encoding" {
		mode = "malformed"
	}
	if mode == "semantic" {
		if _, err := url.QueryUnescape(ex.Request.Query); err != nil {
			return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "invalid_query_encoding"}
		}
	}
	changes := []MutationChange{}
	for _, field := range []struct{ locator, old, new string }{
		{"/request/path", original.Request.Path, ex.Request.Path},
		{"/request/query", original.Request.Query, ex.Request.Query},
	} {
		if field.old != field.new {
			changes = append(changes, MutationChange{Category: "uri", Operator: strings.TrimPrefix(opName, "uri:"), Family: "uri", Locator: field.locator, OldValue: field.old, NewValue: field.new, Mode: mode, ExpectedRules: []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseDiff}})
		}
	}
	return MutationResult{Exchange: ex, Operators: []string{opName}, Status: MutationApplied, Changes: changes}
}

func (m *URIMutator) urlBudget() int {
	return urlBudget(m.MaxURLLen)
}

func uriTargetLength(ex model.Exchange) int {
	return ex.Request.RequestTargetLength()
}

func (m *URIMutator) mutatePathSegments(ex model.Exchange, rng *rand.Rand) model.Exchange {
	segments := strings.Split(strings.TrimPrefix(ex.Request.Path, "/"), "/")
	if len(segments) == 0 {
		return ex
	}

	op := rng.Intn(4)
	switch op {
	case 0: // insert random segment
		idx := rng.Intn(len(segments) + 1)
		seg := randomString(rng, 3+rng.Intn(12))
		newSegs := make([]string, 0, len(segments)+1)
		newSegs = append(newSegs, segments[:idx]...)
		newSegs = append(newSegs, seg)
		newSegs = append(newSegs, segments[idx:]...)
		segments = newSegs
	case 1: // delete a segment
		if len(segments) > 1 {
			idx := rng.Intn(len(segments))
			segments = append(segments[:idx], segments[idx+1:]...)
		}
	case 2: // duplicate a segment
		idx := rng.Intn(len(segments))
		newSegs := make([]string, 0, len(segments)+1)
		newSegs = append(newSegs, segments[:idx+1]...)
		newSegs = append(newSegs, segments[idx])
		newSegs = append(newSegs, segments[idx+1:]...)
		segments = newSegs
	case 3: // empty a segment
		idx := rng.Intn(len(segments))
		segments[idx] = ""
	}

	ex.Request.Path = "/" + strings.Join(segments, "/")
	return ex
}

func (m *URIMutator) mutateQueryParams(ex model.Exchange, rng *rand.Rand) model.Exchange {
	// Work on raw occurrences so unrelated order, escaping, and repeated
	// values survive. Values.Set/Encode would collapse and normalize them.
	var parts []string
	if ex.Request.Query != "" {
		parts = strings.Split(ex.Request.Query, "&")
	}
	op := 0
	if len(parts) > 0 {
		op = rng.Intn(4)
	}
	switch op {
	case 0: // add new param
		key := randomString(rng, 3+rng.Intn(8))
		parts = append(parts, key+"="+randomString(rng, 5+rng.Intn(20)))
	case 1: // duplicate one occurrence, preserving other values
		i := rng.Intn(len(parts))
		parts = append(parts, parts[i])
	case 2: // empty value
		i := rng.Intn(len(parts))
		key, value, hasValue := strings.Cut(parts[i], "=")
		if !hasValue || value == "" {
			parts[i] = key + "=ffz"
		} else {
			parts[i] = key + "="
		}
	case 3: // long value
		i := rng.Intn(len(parts))
		key, value, _ := strings.Cut(parts[i], "=")
		available := m.urlBudget() - uriTargetLength(ex) + len(value)
		length := min(256+rng.Intn(512), available, 65536)
		if length <= 0 {
			return ex
		}
		parts[i] = key + "=" + strings.Repeat("A", length)
	}
	ex.Request.Query = strings.Join(parts, "&")
	return ex
}

func (m *URIMutator) injectReservedChars(ex model.Exchange, rng *rand.Rand) model.Exchange {
	ch := reservedChars[rng.Intn(len(reservedChars))]
	if rng.Intn(2) == 0 {
		// Append escaped data without splitting an existing %XX triplet or
		// allowing ?/# to change the request target's query/fragment.
		ex.Request.Path += url.PathEscape(ch)
	} else {
		// Inject into query
		if ex.Request.Query == "" {
			ex.Request.Query = "x=" + url.QueryEscape(ch)
		} else {
			parts := strings.Split(ex.Request.Query, "&")
			i := rng.Intn(len(parts))
			key, value, _ := strings.Cut(parts[i], "=")
			parts[i] = key + "=" + value + url.QueryEscape(ch)
			ex.Request.Query = strings.Join(parts, "&")
		}
	}
	return ex
}

func (m *URIMutator) injectInvalidEncoding(ex model.Exchange, rng *rand.Rand) model.Exchange {
	enc := "%252F"
	if m.AllowMalformed {
		// Invalid path escapes cannot be sent by net/http. RawQuery can
		// carry them, so malformed probes are explicitly confined there.
		enc = invalidPercentEncodings[rng.Intn(len(invalidPercentEncodings)-1)]
	}
	if !m.AllowMalformed && rng.Intn(2) == 0 {
		ex.Request.Path += enc
	} else {
		if ex.Request.Query == "" {
			ex.Request.Query = "q=" + enc
		} else {
			parts := strings.Split(ex.Request.Query, "&")
			i := rng.Intn(len(parts))
			key, value, _ := strings.Cut(parts[i], "=")
			parts[i] = key + "=" + value + enc
			ex.Request.Query = strings.Join(parts, "&")
		}
	}
	return ex
}

func (m *URIMutator) slashManipulation(ex model.Exchange, rng *rand.Rand) model.Exchange {
	op := rng.Intn(4)
	switch op {
	case 0: // trailing slash toggle
		if len(ex.Request.Path) > 1 && strings.HasSuffix(ex.Request.Path, "/") {
			ex.Request.Path = strings.TrimSuffix(ex.Request.Path, "/")
		} else {
			ex.Request.Path += "/"
		}
	case 1: // double slashes
		ex.Request.Path = strings.Replace(ex.Request.Path, "/", "//", 1)
	case 2: // dot segment
		ex.Request.Path = ex.Request.Path + "/.."
	case 3: // encoded slash
		if len(ex.Request.Path) > 1 && strings.Contains(ex.Request.Path[1:], "/") {
			ex.Request.Path = "/" + strings.Replace(ex.Request.Path[1:], "/", "%2F", 1)
		} else {
			ex.Request.Path += "%2F"
		}
	}
	return ex
}

func (m *URIMutator) longValue(ex model.Exchange, rng *rand.Rand) model.Exchange {
	available := m.urlBudget() - uriTargetLength(ex) - 1
	if available <= 0 {
		return ex
	}
	length := min(available, 65536)
	if length > 1 {
		length = length/2 + rng.Intn(length-length/2+1)
	}
	longSeg := strings.Repeat("A", length)
	ex.Request.Path = ex.Request.Path + "/" + longSeg
	return ex
}

// randomString returns a random alphanumeric string of length n using the
// given RNG to select characters.
func randomString(rng *rand.Rand, n int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = charset[rng.Intn(len(charset))]
	}
	return string(b)
}
