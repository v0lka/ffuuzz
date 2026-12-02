package mutate

import (
	"encoding/base64"
	"math"
	"math/rand"
	"net/textproto"
	"reflect"
	"strconv"
	"strings"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

// builtinHeaderDict provides common header names and fuzz-interesting values.
var builtinHeaderDict = map[string][]string{
	"Content-Type":    {"text/html", "application/xml", "multipart/form-data", "text/plain", "application/octet-stream", "application/x-www-form-urlencoded"},
	"Accept":          {"*/*", "text/html", "application/xml", "application/json", "image/webp"},
	"Authorization":   {"Bearer AAAA", "Basic dGVzdDp0ZXN0", "Bearer " + strings.Repeat("A", 512), ""},
	"X-Forwarded-For": {"127.0.0.1", "::1", "0.0.0.0", strings.Repeat("1", 256)},
	// Host-like defaults use reserved names; user dictionaries may supply owned hosts.
	"X-Forwarded-Host": {"localhost", "callback.ffuuzz.invalid", strings.Repeat("a", 256) + ".invalid"},
	"User-Agent":       {"", strings.Repeat("X", 4096), "Mozilla/5.0 (compatible; MSIE 6.0)"},
	"Referer":          {"", "https://callback.ffuuzz.invalid", "javascript:alert(1)"},
	"Cookie":           {"a=b", strings.Repeat("c=d; ", 200), ""},
}

// HeaderMutator applies mutations to HTTP request headers.
type HeaderMutator struct {
	MaxURLLen      int
	MaxBodyLen     int
	AllowMalformed bool
	MaxHdrLen      int
	UserDict       *Dictionary
	EnabledOps     []string // nil = all enabled; non-nil empty = disabled
}

func (m *HeaderMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ex = cloneExchange(ex)
	original := cloneExchange(ex)
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "disabled_or_missing_rng"}
	}
	ops := m.EnabledOps
	if ops == nil {
		ops = defaultOperators("header", operatorFeatures{malformedHeaders: m.AllowMalformed})
	}
	if len(ops) == 0 {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "no_enabled_operators"}
	}
	op := ops[rng.Intn(len(ops))]
	if op == "conflicting" {
		if !m.AllowMalformed {
			return mutationOutcome(original, MutationSkipped, "malformed_headers_disabled")
		}
		body, ok := decodedBody(ex, 0)
		if !ok {
			return mutationOutcome(original, MutationSkipped, "invalid_truncated_or_oversized_body")
		}
		if len(body) == 0 {
			body = []byte("x")
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(body)
		}
		if ex.Request.Headers == nil {
			ex.Request.Headers = make(map[string][]string)
		}
		deleteHeader(ex.Request.Headers, "Content-Length")
		deleteHeader(ex.Request.Headers, "Transfer-Encoding")
		n := strconv.Itoa(len(body))
		if rng.Intn(2) == 0 {
			ex.Request.HTTP1Framing = "conflicting_content_length"
			ex.Request.Headers["Content-Length"] = []string{n, strconv.Itoa(len(body) + 1)}
		} else {
			ex.Request.HTTP1Framing = "content_length_transfer_encoding"
			ex.Request.Headers["Content-Length"] = []string{n}
			ex.Request.Headers["Transfer-Encoding"] = []string{"chunked"}
		}
		return finishMutation(original, ex, "header", op, "malformed", m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
	}
	if ex.Request.Headers == nil {
		ex.Request.Headers = make(map[string][]string)
	}
	switch op {
	case "add":
		ex = m.addHeader(ex, rng)
	case "remove":
		ex = m.removeHeader(ex, rng)
	case "duplicate":
		ex = m.duplicateHeader(ex, rng)
	case "long_value":
		ex = m.longValue(ex, rng)
	case "dict_substitute":
		ex = m.dictSubstitute(ex, rng)
	default:
		return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "unknown_header_operator"}
	}
	var changes []MutationChange
	for _, header := range changedHeaders(original.Request.Headers, ex.Request.Headers) {
		for _, v := range header.new {
			if len(v) > m.headerBudget() {
				return MutationResult{Exchange: original, Status: MutationSkipped, Reason: "header_budget_exceeded"}
			}
			if !validHeaderValue(v) {
				return MutationResult{Exchange: original, Status: MutationGenerationError, Reason: "invalid_header_value"}
			}
		}
		changes = append(changes, header.evidence("header", op, "semantic"))
	}
	if len(changes) == 0 {
		return MutationResult{Exchange: original, Status: MutationNoOp, Reason: "no_applicable_header_change"}
	}
	return MutationResult{Exchange: ex, Operators: []string{"header:" + op}, Status: MutationApplied, Changes: changes}
}

func (m *HeaderMutator) headerBudget() int {
	return headerBudget(m.MaxHdrLen)
}

// These fields are handled specially (or removed) by the current replayer.
func mutableHeader(name string) bool {
	if !validHeaderName(name) {
		return false
	}
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "trailer", "accept-encoding", "user-agent":
		// An absent User-Agent is automatically restored by net/http.
		return false
	}
	return true
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

func validHeaderValue(v string) bool {
	if strings.Trim(v, " \t") != v {
		return false // net/http trims surrounding whitespace
	}
	for i := 0; i < len(v); i++ {
		if v[i] == 127 || v[i] < 32 && v[i] != '\t' {
			return false
		}
	}
	return true
}

func mutableHeaderKeys(h map[string][]string) []string {
	var keys []string
	for _, k := range mapKeys(h) {
		if !mutableHeader(k) || len(h[k]) == 0 {
			continue
		}
		ambiguous := false
		for other := range h {
			if other != k && strings.EqualFold(other, k) {
				ambiguous = true
			}
		}
		if !ambiguous {
			keys = append(keys, k)
		}
	}
	return keys
}

func (m *HeaderMutator) addHeader(ex model.Exchange, rng *rand.Rand) model.Exchange {
	name := "X-Fuzz-" + randomString(rng, 5+rng.Intn(10))
	for {
		collision := false
		for existing := range ex.Request.Headers {
			if strings.EqualFold(name, existing) {
				collision = true
			}
		}
		if !collision {
			break
		}
		name += "X"
	}
	value := randomString(rng, min(10+rng.Intn(50), m.headerBudget(), 65536))
	ex.Request.Headers[name] = []string{value}
	return ex
}

func (m *HeaderMutator) removeHeader(ex model.Exchange, rng *rand.Rand) model.Exchange {
	keys := mutableHeaderKeys(ex.Request.Headers)
	if len(keys) == 0 {
		return ex
	}
	key := keys[rng.Intn(len(keys))]
	delete(ex.Request.Headers, key)
	return ex
}

func (m *HeaderMutator) duplicateHeader(ex model.Exchange, rng *rand.Rand) model.Exchange {
	keys := mutableHeaderKeys(ex.Request.Headers)
	if len(keys) == 0 {
		return ex
	}
	key := keys[rng.Intn(len(keys))]
	vals := ex.Request.Headers[key]
	if len(vals) > 0 {
		ex.Request.Headers[key] = append(vals, vals[0])
	}
	return ex
}

func (m *HeaderMutator) longValue(ex model.Exchange, rng *rand.Rand) model.Exchange {
	maxLen := min(m.headerBudget(), 65536)
	keys := mutableHeaderKeys(ex.Request.Headers)
	if len(keys) == 0 {
		ex.Request.Headers["X-Fuzz-Long"] = []string{strings.Repeat("B", maxLen)}
		return ex
	}
	key := keys[rng.Intn(len(keys))]
	length := maxLen
	if maxLen > 1 {
		length = maxLen/2 + rng.Intn(maxLen-maxLen/2+1)
	}
	vals := ex.Request.Headers[key]
	if len(vals) == 0 {
		vals = []string{""}
	}
	vals[0] = strings.Repeat("B", length)
	ex.Request.Headers[key] = vals
	return ex
}

func (m *HeaderMutator) dictSubstitute(ex model.Exchange, rng *rand.Rand) model.Exchange {
	dict := mergeUserDict(builtinHeaderDict, m.UserDict, ex.Request.Path)
	// Remove values that the transport would reject or normalize. Match names
	// case-insensitively so user entries never add a second casing of a field.
	filtered := make(map[string][]string)
	for _, name := range mapKeys(dict) {
		if !mutableHeader(name) {
			continue
		}
		key := textproto.CanonicalMIMEHeaderKey(name)
		matches := 0
		for _, existing := range mapKeys(ex.Request.Headers) {
			if strings.EqualFold(existing, name) {
				key = existing
				matches++
			}
		}
		if matches > 1 {
			continue
		}
		for _, value := range dict[name] {
			if len(value) <= m.headerBudget() && validHeaderValue(value) && !reflect.DeepEqual(ex.Request.Headers[key], []string{value}) {
				filtered[key] = append(filtered[key], value)
			}
		}
	}
	dictKeys := mapKeys(filtered)
	if len(dictKeys) == 0 {
		return ex
	}
	key := dictKeys[rng.Intn(len(dictKeys))]
	vals := filtered[key]
	val := vals[rng.Intn(len(vals))]
	ex.Request.Headers[key] = []string{val}
	return ex
}

// mergeUserDict returns endpoint-aware header→values from the user dictionary,
// merging user-supplied entries with built-in dict values.
func mergeUserDict(builtin map[string][]string, userDict *Dictionary, path string) map[string][]string {
	result := make(map[string][]string)
	for _, k := range mapKeys(builtin) {
		h := strings.ToLower(k)
		result[h] = append(result[h], builtin[k]...)
	}
	if userDict == nil {
		return result
	}
	// Enrich with all user dictionary headers for this endpoint
	paths := []string{path}
	if normalized := endpoint.NormalizePath(path); normalized != path {
		paths = append(paths, normalized)
	}
	for _, scope := range paths {
		for _, h := range userDict.AllHeaders(scope) {
			userVals := userDict.ValuesForHeader(scope, h)
			if _, exists := result[h]; exists {
				result[h] = append(result[h], userVals...)
			} else {
				dest := make([]string, len(userVals))
				copy(dest, userVals)
				result[h] = dest
			}
		}
	}
	return result
}
