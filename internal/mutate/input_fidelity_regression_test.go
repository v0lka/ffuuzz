package mutate

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// Small wide documents must be rejected before derived pointers amplify storage.
func TestJSONPointerStorageBudget(t *testing.T) {
	cases := map[string]string{
		"long_key":    `{"` + strings.Repeat("k", maxJSONPointerBytes) + `":0}`,
		"escaped_key": `{"` + strings.Repeat("/", maxJSONPointerBytes/2) + `":0}`,
		"aggregate":   `{"` + strings.Repeat("k", 2000) + `":[` + strings.Repeat(`"x",`, 2999) + `"x"]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			parser := jsonSpanParser{body: []byte(body)}
			if _, err := parser.parse("", 0); err == nil || err.Error() != "json_pointer_budget_exceeded" {
				t.Fatal("pointer expansion was not bounded", err)
			}
			if parser.pointerBytes > maxJSONPointersBytes {
				t.Fatal("aggregate pointer budget exceeded")
			}
			ex := protocolExchange("application/json", body)
			result := (&JSONMutator{}).Mutate(ex, newRNG(1), 1)
			if result.Status != MutationSkipped || result.Reason != "json_pointer_budget_exceeded" || !reflect.DeepEqual(result.Exchange, ex) {
				t.Fatal("over-budget seed was changed", result.Status, result.Reason)
			}
		})
	}
	parser := jsonSpanParser{body: []byte(`{"a/b":{"~key":["x"]}}`)}
	if _, err := parser.parse("", 0); err != nil || parser.nodes[len(parser.nodes)-1].pointer != "/a~1b/~0key/0" {
		t.Fatal("ordinary escaped pointer changed", err)
	}
}

// Grammar scalars preserve neighbours, including their numeric and escaped spelling.
func TestGrammarScalarPreservesSourceBytes(t *testing.T) {
	body := " \n{ \"email\" : \"old@example.invalid\", \"literal\": \"\\u0061\", \"n\": 1e0 }\n"
	ex := protocolExchange("application/json", body)
	result := (&GrammarAwareStringMutator{EnabledOps: []string{"email"}}).Mutate(ex, newRNG(1), 1)
	assertMutationEvidence(t, ex, result)
	if result.Status != MutationApplied {
		t.Fatal(result.Reason)
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(protocolBody(t, result.Exchange), &values); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(body, `"old@example.invalid"`, string(values["email"]), 1)
	if string(protocolBody(t, result.Exchange)) != want {
		t.Fatal("grammar rewrote unrelated bytes")
	}
	for _, body := range []string{`{"email":"old@example.invalid","role":"one","role":"two"}`, `{"email":"old@example.invalid","other":{"a":1,"a":2}}`} {
		ex := protocolExchange("application/json", body)
		result := (&GrammarAwareStringMutator{EnabledOps: []string{"email"}}).Mutate(ex, newRNG(1), 1)
		if result.Status != MutationSkipped || result.Reason != "ambiguous_duplicate_json_keys" || !reflect.DeepEqual(ex, result.Exchange) {
			t.Fatal("ambiguous input was normalized", result.Status, result.Reason)
		}
	}
}

// GET envelopes retain exact neighbouring occurrences and explicitly skip ambiguity.
func TestGraphQLGETEnvelopePreservesUnrelatedBytes(t *testing.T) {
	raw := `z=%20&flag&query=%7B+user+%7B+id+%7D+%7D&a=%2f&dup=1&dup=2&&tail`
	ex := protocolExchange("application/json", "")
	ex.Request.Method = "GET"
	ex.Request.Query = raw
	m := &GraphQLMutator{EnabledOps: []string{"field_injection"}}
	result := m.Mutate(ex, newRNG(1), 1)
	assertMutationEvidence(t, ex, result)
	if result.Status != MutationApplied {
		t.Fatal(result.Reason)
	}
	parts := strings.Split(result.Exchange.Request.Query, "&")
	original := strings.Split(raw, "&")
	if len(parts) != len(original) {
		t.Fatal("query occurrences disappeared")
	}
	for i := range original {
		if i != 2 && original[i] != parts[i] {
			t.Fatal("unrelated query changed", i)
		}
	}
	values, err := url.ParseQuery(result.Exchange.Request.Query)
	if err != nil || !strings.Contains(values.Get("query"), "_ffuuzzMissingField") {
		t.Fatal("query was not changed", err)
	}
	for _, raw := range []string{raw + `&query=%7Bx%7D`, raw + `&operationName=Q&operationName=Other`} {
		ex.Request.Query = raw
		result := m.Mutate(ex, newRNG(1), 1)
		if result.Status != MutationSkipped || result.Reason != "ambiguous_graphql_envelope" || !reflect.DeepEqual(result.Exchange, ex) {
			t.Fatal("ambiguous GET envelope was rewritten", result.Status, result.Reason)
		}
	}
}

// JSON edits operate on the selected span; batching retains each original envelope.
func TestGraphQLJSONEnvelopePreservesUnrelatedBytes(t *testing.T) {
	for _, op := range []string{"field_injection", "variable_mutate", "batch"} {
		t.Run(op, func(t *testing.T) {
			body := ` { "query" : "query Q($id: ID!) { user(id:$id) { id } }", "operationName":"Q", "variables" : { "id" : "old" }, "literal":"\u0061", "n":1e0 } `
			ex := protocolExchange("application/json", body)
			result := (&GraphQLMutator{EnabledOps: []string{op}, MaxBatch: 2}).Mutate(ex, newRNG(1), 1)
			assertMutationEvidence(t, ex, result)
			if result.Status != MutationApplied {
				t.Fatal(result.Reason)
			}
			out := string(protocolBody(t, result.Exchange))
			if !json.Valid([]byte(out)) {
				t.Fatal("invalid envelope")
			}
			switch op {
			case "batch":
				if !strings.Contains(out, strings.TrimSpace(body)+","+strings.TrimSpace(body)) {
					t.Fatal("batch reserialized original envelopes", out)
				}
			case "variable_mutate":
				if out != strings.Replace(body, `"old"`, `{"ffuuzz":"unexpected-type"}`, 1) {
					t.Fatal("variable mutation rewrote its neighbours", out)
				}
			default:
				var values map[string]json.RawMessage
				_ = json.Unmarshal([]byte(out), &values)
				if out != strings.Replace(body, `"query Q($id: ID!) { user(id:$id) { id } }"`, string(values["query"]), 1) {
					t.Fatal("query mutation rewrote its neighbours", out)
				}
			}
		})
	}
	for _, body := range []string{`{"query":"{user{id}}","route":1,"route":2}`, `{"query":"{user{id}}","variables":{"id":1,"id":2}}`} {
		ex := protocolExchange("application/json", body)
		result := (&GraphQLMutator{EnabledOps: []string{"field_injection"}}).Mutate(ex, newRNG(1), 1)
		if result.Status != MutationSkipped || result.Reason != "ambiguous_duplicate_json_keys" || !reflect.DeepEqual(result.Exchange, ex) {
			t.Fatal("ambiguous JSON envelope was normalized", result.Status, result.Reason)
		}
	}
}

// Introspection removes only the two obsolete fields regardless of member placement.
func TestGraphQLIntrospectionRetainsOtherMembers(t *testing.T) {
	for _, body := range []string{
		`{"operationName":"Q","variables":{"id":1},"query":"query Q {user{id}}","keep":"\u0061"}`,
		`{"query":"query Q {user{id}}", "keep":"\u0061", "variables":{"id":1}, "operationName":"Q"}`,
		`{"variables":{"id":1}, "query":"query Q {user{id}}", "operationName":"Q", "keep":"\u0061"}`,
		`{"operationName":"Q", "query":"query Q {user{id}}", "variables":{"id":1}}`,
	} {
		ex := protocolExchange("application/json", body)
		result := (&GraphQLMutator{EnabledOps: []string{"introspection"}}).Mutate(ex, newRNG(1), 1)
		assertMutationEvidence(t, ex, result)
		if result.Status != MutationApplied {
			t.Fatal(result.Reason)
		}
		out := protocolBody(t, result.Exchange)
		var values map[string]json.RawMessage
		if err := json.Unmarshal(out, &values); err != nil {
			t.Fatal("invalid removal", string(out), err)
		}
		if values["variables"] != nil || values["operationName"] != nil {
			t.Fatal("obsolete operation context remained")
		}
		if strings.Contains(body, `"keep"`) && !strings.Contains(string(out), `"keep":"\u0061"`) {
			t.Fatal("unrelated member spelling changed", string(out))
		}
	}
}
