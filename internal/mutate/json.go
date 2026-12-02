package mutate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"math/rand"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
)

// JSONMutator changes one value while preserving bytes outside its JSON Pointer.
type JSONMutator struct {
	MaxBodyLen     int
	EnabledOps     []string // nil = semantic defaults; non-nil empty = disabled
	AllowMalformed bool     // explicitly enables invalid_number wire payloads
}

const (
	maxJSONMutationDepth = 128
	maxJSONMutationNodes = 16384
	maxJSONPointerBytes  = 4096
	maxJSONPointersBytes = 4 << 20
)

func (m *JSONMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ex = cloneExchange(ex)
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "disabled_or_missing_rng"}
	}
	if !isJSONType(contentType(ex)) {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "non_json_content_type"}
	}
	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !ok {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "invalid_truncated_or_oversized_body"}
	}
	if len(body) == 0 {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "empty_body"}
	}
	if !json.Valid(body) {
		return MutationResult{Exchange: ex, Status: MutationGenerationError, Reason: "invalid_json_input"}
	}
	parser := jsonSpanParser{body: body}
	if _, err := parser.parse("", 0); err != nil {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: err.Error()}
	}
	ops := resolveOps(m.EnabledOps, allJSONOps)
	var available []string
	for _, op := range ops {
		if op != "invalid_number" || m.AllowMalformed {
			available = append(available, op)
		}
	}
	if len(available) == 0 {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "no_enabled_operators_or_malformed_disabled"}
	}
	op := available[rng.Intn(len(available))]
	var targets []*jsonSpan
	for _, node := range parser.nodes {
		switch op {
		case "type_substitute", "depth_stress":
			targets = append(targets, node)
		case "object_key":
			if _, ok := node.value.(map[string]any); ok {
				targets = append(targets, node)
			}
		case "array_mutation":
			if _, ok := node.value.([]any); ok {
				targets = append(targets, node)
			}
		case "boundary_values", "invalid_number":
			if _, ok := node.value.(json.Number); ok {
				targets = append(targets, node)
			}
		case "string_mutation":
			if _, ok := node.value.(string); ok {
				targets = append(targets, node)
			}
		default:
			return MutationResult{Exchange: ex, Status: MutationGenerationError, Reason: "unknown_json_operator"}
		}
	}
	if len(targets) == 0 {
		return MutationResult{Exchange: ex, Status: MutationNoOp, Reason: "no_applicable_json_target"}
	}
	node := targets[rng.Intn(len(targets))]
	old := body[node.start:node.end]
	mode, family := "semantic", "json_"+op
	var replacement []byte
	var err error
	if op == "invalid_number" {
		replacement = []byte([]string{"NaN", "Infinity", "-Infinity"}[rng.Intn(3)])
		mode, family = "malformed", "invalid_number"
	} else {
		value := node.value
		switch op {
		case "type_substitute":
			value = substituteJSONType(value, rng)
		case "object_key":
			value = mutateJSONObject(value.(map[string]any), rng)
		case "array_mutation":
			value = mutateJSONArray(value.([]any), rng)
		case "boundary_values":
			boundaries := []json.Number{"0", "-0", "1", "-1", "2147483647", "2147483648", "-2147483648", "-2147483649", "9223372036854775807", "9223372036854775808", "-9223372036854775808", "-9223372036854775809", "9007199254740991", "9007199254740992", "9007199254740993", "1e308", "-1e308", "1e-308"}
			choices := make([]json.Number, 0, len(boundaries))
			for _, boundary := range boundaries {
				if string(boundary) != string(old) {
					choices = append(choices, boundary)
				}
			}
			value = choices[rng.Intn(len(choices))]
		case "depth_stress":
			depth := min(20+rng.Intn(80), maxJSONMutationDepth-node.depth-jsonValueDepth(value))
			if depth <= 0 {
				return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "json_depth_budget_exceeded"}
			}
			for i := 0; i < depth; i++ {
				if rng.Intn(2) == 0 {
					value = map[string]any{"n": value}
				} else {
					value = []any{value}
				}
			}
		case "string_mutation":
			var choices []string
			for _, payload := range fuzzStrings {
				if payload != value.(string) {
					choices = append(choices, payload)
				}
			}
			value = choices[rng.Intn(len(choices))]
			family = jsonPayloadFamily(value.(string))
		}
		replacement, err = json.Marshal(value)
		if err != nil {
			return MutationResult{Exchange: ex, Status: MutationGenerationError, Reason: "json_serialization_failed"}
		}
	}
	if bytes.Equal(old, replacement) {
		return MutationResult{Exchange: ex, Status: MutationNoOp, Reason: "json_target_unchanged"}
	}
	if len(body)-len(old)+len(replacement) > bodyBudget(m.MaxBodyLen) {
		return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "body_budget_exceeded"}
	}
	out := make([]byte, 0, len(body)-len(old)+len(replacement))
	out = append(out, body[:node.start]...)
	out = append(out, replacement...)
	out = append(out, body[node.end:]...)
	if mode == "semantic" {
		check := jsonSpanParser{body: out}
		if _, err := check.parse("", 0); err != nil {
			return MutationResult{Exchange: ex, Status: MutationSkipped, Reason: "json_structure_budget_exceeded"}
		}
	}
	ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(out)
	ex.Request.BodyTruncated = false
	deleteHeader(ex.Request.Headers, "Content-Length")
	change := MutationChange{Category: "json", Operator: op, Family: family, Locator: "/request/body" + node.pointer,
		JSONPointer: node.pointer, OldValue: string(old), NewValue: string(replacement), Mode: mode,
		ExpectedRules: []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseDiff}}
	return MutationResult{Exchange: ex, Operators: []string{"json:" + op}, Status: MutationApplied, Changes: []MutationChange{change}}
}

func jsonType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case json.Number:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}
func substituteJSONType(v any, rng *rand.Rand) any {
	values := []any{nil, true, json.Number("0"), "fuzz", []any{json.Number("1"), "a", nil}, map[string]any{"fuzz": true}}
	var choices []any
	for _, candidate := range values {
		if jsonType(candidate) != jsonType(v) {
			choices = append(choices, candidate)
		}
	}
	return choices[rng.Intn(len(choices))]
}
func mutateJSONObject(obj map[string]any, rng *rand.Rand) any {
	keys := mapKeys(obj)
	newKey := func() string {
		key := "_fuzz_" + randomString(rng, 5+rng.Intn(10))
		for {
			if _, exists := obj[key]; !exists {
				return key
			}
			key += "_"
		}
	}
	if len(keys) == 0 {
		obj[newKey()] = "fuzz"
		return obj
	}
	switch rng.Intn(4) {
	case 0:
		obj[newKey()] = "fuzz"
	case 1:
		delete(obj, keys[rng.Intn(len(keys))])
	case 2:
		obj[newKey()] = obj[keys[rng.Intn(len(keys))]]
	case 3:
		key := keys[rng.Intn(len(keys))]
		obj[newKey()] = obj[key]
		delete(obj, key)
	}
	return obj
}
func mutateJSONArray(arr []any, rng *rand.Rand) any {
	if len(arr) == 0 {
		return []any{"fuzz"}
	}
	switch rng.Intn(4) {
	case 0:
		return append(arr, arr[rng.Intn(len(arr))])
	case 1:
		return append(arr, substituteJSONType(nil, rng))
	case 2:
		i := rng.Intn(len(arr))
		return append(arr[:i], arr[i+1:]...)
	default:
		return []any{}
	}
}
func jsonValueDepth(v any) int {
	depth := 0
	switch v := v.(type) {
	case map[string]any:
		for _, child := range v {
			depth = max(depth, 1+jsonValueDepth(child))
		}
	case []any:
		for _, child := range v {
			depth = max(depth, 1+jsonValueDepth(child))
		}
	}
	return depth
}
func jsonPayloadFamily(s string) string {
	switch {
	case strings.Contains(s, "<!DOCTYPE"):
		return "xxe"
	case strings.Contains(s, "__proto__") || strings.Contains(s, "constructor"):
		return "prototype_pollution"
	case strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "file://") || strings.HasPrefix(s, "gopher://"):
		return "ssrf"
	case strings.Contains(s, "jndi:"):
		return "jndi"
	case strings.Contains(s, "SLEEP(") || strings.Contains(s, "WAITFOR") || strings.Contains(s, " OR ") || strings.Contains(s, " AND ") || strings.Contains(s, "UNION") || strings.Contains(s, "admin'--") || strings.Contains(s, "EXEC "):
		return "sql_injection"
	case strings.Contains(s, "alert(") || strings.Contains(s, "onfocus="):
		return "xss"
	case strings.Contains(s, "7*7"):
		return "template_injection"
	case strings.Contains(s, "../") || strings.Contains(s, "..\\"):
		return "path_traversal"
	case strings.Contains(s, "X-Injected:"):
		return "header_injection"
	case strings.Contains(s, "id") || strings.Contains(s, "whoami") || strings.Contains(s, "sleep") || strings.Contains(s, "ping") || strings.Contains(s, "ls ") || strings.Contains(s, "passwd"):
		return "command_injection"
	case len(s) >= 1024:
		return "size_boundary"
	case s == "":
		return "empty_string"
	default:
		return "unicode_or_control"
	}
}

// Span traversal follows source order and keeps numbers as json.Number.
// Duplicate keys are rejected because their JSON Pointers would be ambiguous.
type jsonSpan struct {
	pointer    string
	start, end int
	depth      int
	value      any
}
type jsonSpanParser struct {
	body         []byte
	pos          int
	nodes        []*jsonSpan
	pointerBytes int
}
type jsonSpanError string

func (e jsonSpanError) Error() string { return string(e) }
func (p *jsonSpanParser) whitespace() {
	for p.pos < len(p.body) && strings.ContainsRune(" \t\r\n", rune(p.body[p.pos])) {
		p.pos++
	}
}
func (p *jsonSpanParser) quoted() string {
	start := p.pos
	p.pos++
	for p.pos < len(p.body) {
		c := p.body[p.pos]
		p.pos++
		if c == '\\' {
			p.pos++
		} else if c == '"' {
			break
		}
	}
	var value string
	_ = json.Unmarshal(p.body[start:p.pos], &value)
	return value
}

// parse is called only for a complete json.Valid document.
func (p *jsonSpanParser) parse(pointer string, depth int) (*jsonSpan, error) {
	if len(pointer) > maxJSONPointerBytes {
		return nil, jsonSpanError("json_pointer_budget_exceeded")
	}
	if depth > maxJSONMutationDepth || len(p.nodes) >= maxJSONMutationNodes {
		return nil, jsonSpanError("json_structure_budget_exceeded")
	}
	p.whitespace()
	node := &jsonSpan{pointer: pointer, start: p.pos, depth: depth}
	p.nodes = append(p.nodes, node)
	switch p.body[p.pos] {
	case '{':
		p.pos++
		obj := map[string]any{}
		p.whitespace()
		for p.body[p.pos] != '}' {
			key := p.quoted()
			if _, exists := obj[key]; exists {
				return nil, jsonSpanError("ambiguous_duplicate_json_keys")
			}
			p.whitespace()
			p.pos++
			childPointer, err := p.childPointer(pointer, key)
			if err != nil {
				return nil, err
			}
			child, err := p.parse(childPointer, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = child.value
			p.whitespace()
			if p.body[p.pos] == ',' {
				p.pos++
				p.whitespace()
			}
		}
		p.pos++
		node.value = obj
	case '[':
		p.pos++
		arr := []any{}
		p.whitespace()
		for p.body[p.pos] != ']' {
			childPointer, err := p.childPointer(pointer, strconv.Itoa(len(arr)))
			if err != nil {
				return nil, err
			}
			child, err := p.parse(childPointer, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, child.value)
			p.whitespace()
			if p.body[p.pos] == ',' {
				p.pos++
				p.whitespace()
			}
		}
		p.pos++
		node.value = arr
	case '"':
		node.value = p.quoted()
	default:
		for p.pos < len(p.body) && !strings.ContainsRune(",]} \t\r\n", rune(p.body[p.pos])) {
			p.pos++
		}
		value, err := decodeJSON(p.body[node.start:p.pos])
		if err != nil {
			return nil, err
		}
		node.value = value
	}
	node.end = p.pos
	return node, nil
}

// Bound derived locator storage before escaping or copying a parent prefix.
func (p *jsonSpanParser) childPointer(parent, key string) (string, error) {
	length := len(parent) + 1 + len(key) + strings.Count(key, "~") + strings.Count(key, "/")
	if length > maxJSONPointerBytes || length > maxJSONPointersBytes-p.pointerBytes {
		return "", jsonSpanError("json_pointer_budget_exceeded")
	}
	p.pointerBytes += length
	return parent + "/" + escapeJSONPointer(key), nil
}
