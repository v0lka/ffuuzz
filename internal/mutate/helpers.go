package mutate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"math/rand"
	"mime"
	"slices"
	"strings"

	"ffuuzz/internal/model"
)

const defaultBodyBudget = model.DefaultHTTPBodyBytes

func mutationOutcome(ex model.Exchange, status MutationStatus, reason string) MutationResult {
	return MutationResult{Exchange: cloneExchange(ex), Status: status, Reason: reason}
}

func mutationGuard(ex model.Exchange, rng *rand.Rand, intensity float64, ops, known []string) (MutationResult, bool) {
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) || len(ops) == 0 {
		return mutationOutcome(ex, MutationSkipped, "disabled_or_missing_rng"), true
	}
	for _, op := range ops {
		if !slices.Contains(known, op) {
			return mutationOutcome(ex, MutationGenerationError, "unknown_operator:"+op), true
		}
	}
	return MutationResult{}, false
}

func urlBudget(n int) int {
	if n <= 0 {
		return model.DefaultHTTPURLBytes
	}
	return n
}

// checkedMutation applies category limits to an already complete result.
func checkedMutation(before model.Exchange, result MutationResult, maxURL, maxHeader, maxBody int) MutationResult {
	if result.Status == MutationApplied {
		if reason := mutationBudgetReason(result.Exchange, maxURL, maxHeader, maxBody); reason != "" {
			return mutationOutcome(before, MutationSkipped, reason)
		}
	}
	return result
}

func headerBudget(n int) int {
	if n <= 0 {
		return model.DefaultHTTPHeaderBytes
	}
	return n
}

func headersWithinBudget(headers map[string][]string, limit int) bool {
	for _, values := range headers {
		for _, value := range values {
			if len(value) > limit {
				return false
			}
		}
	}
	return true
}

// finishMutation records exact request fields, including dependent header edits.
// Bodies use base64 so even invalid UTF-8 can be reproduced without conversion.
func finishMutation(before, after model.Exchange, category, op, mode string, maxURL, maxHeader, maxBody int) MutationResult {
	if reason := mutationBudgetReason(after, maxURL, maxHeader, maxBody); reason != "" {
		return mutationOutcome(before, MutationSkipped, reason)
	}
	return describeMutation(before, after, category, op, mode)
}

// Describe exact edits once; callers choose local or combined budget checks.
func describeMutation(before, after model.Exchange, category, op, mode string) MutationResult {
	var changes []MutationChange
	add := func(locator, old, new string) {
		if old != new {
			changes = append(changes, MutationChange{Category: category, Operator: op, Family: category + "_" + op, Locator: locator, OldValue: old, NewValue: new, Mode: mode, ExpectedRules: []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseDiff}})
		}
	}
	add("/request/method", before.Request.Method, after.Request.Method)
	add("/request/path", before.Request.Path, after.Request.Path)
	add("/request/query", before.Request.Query, after.Request.Query)
	add("/request/body_b64", before.Request.BodyB64, after.Request.BodyB64)
	add("/request/http1_framing", before.Request.HTTP1Framing, after.Request.HTTP1Framing)
	oldState, _ := json.Marshal(before.ReplayState)
	newState, _ := json.Marshal(after.ReplayState)
	add("/replay_state", string(oldState), string(newState))
	for _, header := range changedHeaders(before.Request.Headers, after.Request.Headers) {
		change := header.evidence(category, op, mode)
		if change.OldValue != change.NewValue {
			changes = append(changes, change)
		}
	}
	if len(changes) == 0 {
		return mutationOutcome(before, MutationNoOp, "unchanged_request")
	}
	return MutationResult{Exchange: cloneExchange(after), Operators: []string{category + ":" + op}, Status: MutationApplied, Changes: changes}
}

// Validate request budgets without changing the candidate or its evidence.
func mutationBudgetReason(after model.Exchange, maxURL, maxHeader, maxBody int) string {
	if uriTargetLength(after) > urlBudget(maxURL) {
		return "url_budget_exceeded"
	}
	if !headersWithinBudget(after.Request.Headers, headerBudget(maxHeader)) {
		return "header_budget_exceeded"
	}
	if !validMutationBody(after, maxBody) {
		return "invalid_truncated_or_oversized_body"
	}
	return ""
}

type headerChange struct {
	name     string
	old, new []string
}

// Keep absent, nil and empty header values distinct and traverse names in order.
func changedHeaders(before, after map[string][]string) []headerChange {
	keys := make(map[string][]string, len(before)+len(after))
	for key := range before {
		keys[key] = nil
	}
	for key := range after {
		keys[key] = nil
	}
	var changes []headerChange
	for _, key := range mapKeys(keys) {
		old, hadOld := before[key]
		out, hasNew := after[key]
		if hadOld != hasNew || (old == nil) != (out == nil) || !slices.Equal(old, out) {
			changes = append(changes, headerChange{key, old, out})
		}
	}
	return changes
}

// Encode exact values once for both semantic header edits and request-wide diffs.
func (c headerChange) evidence(category, op, mode string) MutationChange {
	old, _ := json.Marshal(c.old)
	out, _ := json.Marshal(c.new)
	return MutationChange{Category: category, Operator: op, Family: category + "_" + op,
		Locator: "/request/headers/" + escapeJSONPointer(c.name), OldValue: string(old), NewValue: string(out),
		Mode: mode, ExpectedRules: []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseDiff}}
}

func escapeJSONPointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func bodyBudget(n int) int {
	if n <= 0 {
		return defaultBodyBudget
	}
	return min(n, model.MaxHTTPRequestBytes)
}
func decodedBody(ex model.Exchange, limit int) ([]byte, bool) {
	limit = bodyBudget(limit)
	// Bound allocation before decoding untrusted corpus data
	if len(ex.Request.BodyB64) > base64.StdEncoding.EncodedLen(limit) {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	return b, err == nil && len(b) <= limit && !ex.Request.BodyTruncated
}
func cloneExchange(ex model.Exchange) model.Exchange { return model.CloneExchange(ex) }
func firstHeaderValue(h map[string][]string, name string) string {
	for _, k := range mapKeys(h) {
		if strings.EqualFold(k, name) && len(h[k]) > 0 {
			return h[k][0]
		}
	}
	return ""
}
func deleteHeader(h map[string][]string, name string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}
func setHeader(h map[string][]string, name string, values ...string) {
	deleteHeader(h, name)
	h[name] = append([]string(nil), values...)
}
func contentType(ex model.Exchange) string {
	t, _, err := mime.ParseMediaType(firstHeaderValue(ex.Request.Headers, "Content-Type"))
	if err != nil {
		return ""
	}
	return strings.ToLower(t)
}
func isJSONType(t string) bool { return t == "application/json" || strings.HasSuffix(t, "+json") }
func bodyMutation(ex model.Exchange, old, out []byte, category, op, mode string, limit int) MutationResult {
	if bytes.Equal(old, out) {
		return mutationOutcome(ex, MutationNoOp, "unchanged_body")
	}
	if len(out) > bodyBudget(limit) {
		return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
	}
	after := cloneExchange(ex)
	after.Request.BodyB64 = encodeMutationBody(out)
	after.Request.BodyTruncated = false
	// net/http derives the actual length from the body. A stale recorded length
	// must not accompany a semantic body mutation
	deleteHeader(after.Request.Headers, "Content-Length")
	return describeMutation(ex, after, category, op, mode)
}
func randomAlphaNum(rng *rand.Rand, n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alphabet[rng.Intn(len(alphabet))])
	}
	return b.String()
}
func decodeJSON(b []byte) (any, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if !json.Valid(b) {
		return nil, &json.SyntaxError{}
	}
	err := d.Decode(&v)
	return v, err
}
