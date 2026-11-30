package mutate

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

// GraphQLMutator parses executable GraphQL (not its schema) before editing source
// spans. It supports raw documents, GET query parameters, JSON envelopes and
// batches. Syntax validity does not imply validity against an unknown schema.
type GraphQLMutator struct {
	MaxURLLen  int
	MaxBodyLen int
	MaxDepth   int // default 12, hard cap 64
	MaxAliases int // default 8, hard cap 64
	MaxBatch   int // default 4, hard cap 16
	EnabledOps []string
}

var allGraphQLOps = []string{"field_injection", "depth_bomb", "alias_abuse", "introspection", "batch", "variable_mutate"}

type gqlEnvelope map[string]json.RawMessage

func bounded(v, def, cap int) int {
	if v <= 0 {
		return def
	}
	if v > cap {
		return cap
	}
	return v
}

func (m *GraphQLMutator) Mutate(ex model.Exchange, rng *rand.Rand, _ float64) MutationResult {
	if rng == nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	ops := resolveOps(m.EnabledOps, allGraphQLOps)
	if len(ops) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	op := ops[rng.Intn(len(ops))]
	// GET envelopes stay in the URL and keep variables/extensions intact.
	if ex.Request.Method == "GET" && ex.Request.Query != "" {
		params, err := rawParams(ex.Request.Query)
		if err != nil || op == "batch" || op == "variable_mutate" {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		var query, name *rawParam
		for i := range params {
			parameter := &params[i]
			switch parameter.key {
			case "query":
				if query != nil {
					return mutationOutcome(ex, MutationSkipped, "ambiguous_graphql_envelope")
				}
				query = parameter
			case "operationName":
				if name != nil {
					return mutationOutcome(ex, MutationSkipped, "ambiguous_graphql_envelope")
				}
				name = parameter
			}
		}
		if query == nil || query.value == "" {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		queryText, _ := url.QueryUnescape(query.value)
		operationName := ""
		if name != nil {
			operationName, _ = url.QueryUnescape(name.value)
		}
		changed, ok := m.mutateQuery(queryText, operationName, op, rng)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		// Preserve every unrelated occurrence, separator and encoded spelling.
		parts := strings.Split(ex.Request.Query, "&")
		kept := parts[:0]
		for _, part := range parts {
			rawKey, _, _ := strings.Cut(part, "=")
			key, _ := url.QueryUnescape(rawKey)
			if op == "introspection" && (key == "operationName" || key == "variables") {
				continue
			}
			if key == "query" {
				part = rawKey + "=" + url.QueryEscape(changed)
			}
			kept = append(kept, part)
		}

		out := cloneExchange(ex)
		out.Request.Query = strings.Join(kept, "&")
		if uriTargetLength(out) > urlBudget(m.MaxURLLen) {
			return mutationOutcome(ex, MutationSkipped, "url_budget_exceeded")
		}
		return describeMutation(ex, out, "graphql", op, "raw")
	}
	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !ok {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	t := contentType(ex)
	if t == "application/graphql" {
		if op == "batch" || op == "variable_mutate" {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		out, ok := m.mutateQuery(string(body), "", op, rng)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		return bodyMutation(ex, body, []byte(out), "graphql", op, "raw", m.MaxBodyLen)
	}
	if !isJSONType(t) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	if !json.Valid(body) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	parser := jsonSpanParser{body: body}
	root, err := parser.parse("", 0)
	if err != nil {
		return mutationOutcome(ex, MutationSkipped, err.Error())
	}
	var envelopes []*jsonSpan
	_, batch := root.value.([]any)
	if batch {
		for _, node := range parser.nodes {
			if node.depth == 1 {
				envelopes = append(envelopes, node)
			}
		}
	} else {
		envelopes = []*jsonSpan{root}
	}
	if len(envelopes) == 0 || len(envelopes) > 16 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	for _, envelope := range envelopes {
		values, ok := envelope.value.(map[string]any)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		query, ok := values["query"].(string)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		if _, err := parseGQL(query); err != nil {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
	}
	envelope := envelopes[rng.Intn(len(envelopes))]
	members := gqlMembers(&parser, envelope)
	values := envelope.value.(map[string]any)
	var edits []gqlEnvelopeEdit
	switch op {
	case "batch":
		count := bounded(m.MaxBatch, 4, 16) - len(envelopes)
		if count <= 0 {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		// Existing envelopes keep their exact bytes when the batch grows.
		raw := body[envelope.start:envelope.end]
		size := len(body) + count*(len(raw)+1)
		if !batch {
			size += 2
		}
		if size > bodyBudget(m.MaxBodyLen) {
			return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
		}
		addition := strings.Repeat(","+string(raw), count)
		if batch {
			edits = append(edits, gqlEnvelopeEdit{root.end - 1, root.end - 1, []byte(addition)})
		} else {
			edits = append(edits, gqlEnvelopeEdit{root.start, root.start, []byte("[")}, gqlEnvelopeEdit{root.end, root.end, []byte(addition + "]")})
		}
	case "variable_mutate":
		variables := gqlMemberNode(members, "variables")
		if variables == nil {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		variableValues, ok := variables.value.(map[string]any)
		if !ok || len(variableValues) == 0 {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		keys := mapKeys(variableValues)
		target := gqlMemberNode(gqlMembers(&parser, variables), keys[rng.Intn(len(keys))])
		edits = append(edits, gqlEnvelopeEdit{target.start, target.end, []byte(`{"ffuuzz":"unexpected-type"}`)})
	default:
		query := values["query"].(string)
		name, _ := values["operationName"].(string)
		changed, ok := m.mutateQuery(query, name, op, rng)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		target := gqlMemberNode(members, "query")
		replacement, _ := json.Marshal(changed)
		edits = append(edits, gqlEnvelopeEdit{target.start, target.end, replacement})
		if op == "introspection" {
			edits = append(edits, gqlRemoveMembers(members, "operationName", "variables")...)
		}
	}
	out, ok := gqlEditEnvelope(body, edits, bodyBudget(m.MaxBodyLen))
	if !ok {
		return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
	}
	return bodyMutation(ex, body, out, "graphql", op, "raw", m.MaxBodyLen)
}

// Member boundaries are recovered from validated spans, without reserializing neighbours.
type gqlMember struct {
	key   string
	start int
	node  *jsonSpan
}

type gqlEnvelopeEdit struct {
	start, end int
	value      []byte
}

func gqlMembers(parser *jsonSpanParser, object *jsonSpan) []gqlMember {
	var members []gqlMember
	cursor := object.start + 1
	for _, node := range parser.nodes {
		if node.start <= object.start || node.end >= object.end || node.depth != object.depth+1 {
			continue
		}
		for strings.ContainsRune(" \t\r\n,", rune(parser.body[cursor])) {
			cursor++
		}
		key := node.pointer[len(object.pointer)+1:]
		key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		members = append(members, gqlMember{key, cursor, node})
		cursor = node.end
	}
	return members
}

func gqlMemberNode(members []gqlMember, key string) *jsonSpan {
	for _, member := range members {
		if member.key == key {
			return member.node
		}
	}
	return nil
}

// Adjacent removals share one comma range, keeping retained fields untouched.
func gqlRemoveMembers(members []gqlMember, names ...string) []gqlEnvelopeEdit {
	remove := func(key string) bool {
		for _, name := range names {
			if name == key {
				return true
			}
		}
		return false
	}
	var edits []gqlEnvelopeEdit
	for i := 0; i < len(members); {
		if !remove(members[i].key) {
			i++
			continue
		}
		end := i + 1
		for end < len(members) && remove(members[end].key) {
			end++
		}
		startByte, endByte := members[i].start, members[end-1].node.end
		if end < len(members) {
			endByte = members[end].start
		} else if i > 0 {
			startByte = members[i-1].node.end
		}
		edits = append(edits, gqlEnvelopeEdit{startByte, endByte, nil})
		i = end
	}
	return edits
}

func gqlEditEnvelope(body []byte, edits []gqlEnvelopeEdit, limit int) ([]byte, bool) {
	sort.Slice(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	size := len(body)
	previous := 0
	for _, edit := range edits {
		if edit.start < previous || edit.end < edit.start || edit.end > len(body) {
			return nil, false
		}
		size += len(edit.value) - (edit.end - edit.start)
		previous = edit.end
	}
	if size > limit {
		return nil, false
	}
	out := make([]byte, 0, size)
	previous = 0
	for _, edit := range edits {
		out = append(out, body[previous:edit.start]...)
		out = append(out, edit.value...)
		previous = edit.end
	}
	return append(out, body[previous:]...), true
}

func (m *GraphQLMutator) mutateQuery(query, name, op string, rng *rand.Rand) (string, bool) {
	doc, err := parseGQL(query)
	if err != nil {
		return query, false
	}
	var operation *gqlOperation
	if name != "" {
		for i := range doc.operations {
			if doc.operations[i].name == name {
				operation = &doc.operations[i]
				break
			}
		}
	} else if len(doc.operations) == 1 {
		operation = &doc.operations[0]
	}
	if operation == nil {
		return query, false
	}
	root := operation.set
	inject := ""
	switch op {
	case "field_injection":
		inject = " _ffuuzzMissingField "
	case "depth_bomb":
		field := "ffuuzzDepth"
		for _, f := range root.fields {
			if f.child != nil && f.name != "" {
				field = query[f.nameStart:f.child.start]
				break
			}
		}
		depth := bounded(m.MaxDepth, 12, 64)
		if len(query)+depth*(len(field)+6)+20 > bodyBudget(m.MaxBodyLen) {
			return query, false
		}
		inject = " " + strings.Repeat(field+" { ", depth) + "__typename" + strings.Repeat(" }", depth) + " "
	case "alias_abuse":
		var fields []gqlField
		for _, f := range root.fields {
			if f.name != "" {
				fields = append(fields, f)
			}
		}
		if len(fields) == 0 {
			return query, false
		}
		f := fields[rng.Intn(len(fields))]
		source := query[f.nameStart:f.end]
		prefix := "ffz" + randomAlphaNum(rng, 6)
		if len(query)+bounded(m.MaxAliases, 8, 64)*(len(source)+len(prefix)+10) > bodyBudget(m.MaxBodyLen) {
			return query, false
		}
		for i := 0; i < bounded(m.MaxAliases, 8, 64); i++ {
			inject += fmt.Sprintf(" %s%d: %s ", prefix, i, source)
		}
	case "introspection":
		return "query { __schema { queryType { name } mutationType { name } types { name kind } } }", true
	default:
		return query, false
	}
	out := query[:root.end-1] + inject + query[root.end-1:]
	if _, err := parseGQL(out); err != nil {
		return query, false
	}
	return out, out != query
}

// Minimal, bounded recursive-descent parser for the executable-document grammar
// Strings/block strings/comments are tokens, so braces inside them are not
// mistaken for selection-set boundaries. This is not an SDL/schema validator
