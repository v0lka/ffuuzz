package mutate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGraphQLParser(t *testing.T) {
	valid := []string{`{ user(id: 1) { name } }`, `query A($filter: [Input!] = [{key: "}"}]) @test(a: true) { alias: users(filter:$filter) { ...F ... on User { id } } } fragment F on User { name }`, `query Q { text(value: """ { } # not a comment """) }`, "{ field # } ignored\n }", `mutation M($id: ID!) { delete(id:$id) { id } }`, `query A { __typename } query B { __typename }`}
	for _, q := range valid {
		if _, e := parseGQL(q); e != nil {
			t.Fatalf("valid document rejected: %s: %v", q, e)
		}
	}
	invalid := []string{`{}`, `{ field( ) }`, `query { field(x:01) }`, `query { field(x:"bad) }`, `{ field `, `not graphql`, `{ a(x: [) }`, `query Q($a: Int = $b) { a }`, `fragment F on User { id }`}
	for _, q := range invalid {
		if _, e := parseGQL(q); e == nil {
			t.Fatalf("invalid document accepted: %s", q)
		}
	}
}
func TestGraphQLProtocolOperators(t *testing.T) {
	body := `{"query":"query Q($id: ID!) { user(id: $id) { id name } }","operationName":"Q","variables":{"id":"7"},"extensions":{"trace":9007199254740993}}`
	for _, op := range allGraphQLOps {
		t.Run(op, func(t *testing.T) {
			m := &GraphQLMutator{EnabledOps: []string{op}}
			ex := protocolExchange("application/json", body)
			r := m.Mutate(ex, newRNG(4), 1)
			assertMutationEvidence(t, ex, r)
			if len(r.Operators) != 1 {
				t.Fatalf("not applied: %v", r.Operators)
			}
			b := protocolBody(t, r.Exchange)
			if !json.Valid(b) {
				t.Fatal("invalid JSON envelope")
			}
			if !strings.Contains(string(b), "9007199254740993") {
				t.Fatal("extension precision lost")
			}
			var env gqlEnvelope
			if op == "batch" {
				var batch []gqlEnvelope
				if json.Unmarshal(b, &batch) != nil || len(batch) != 4 {
					t.Fatal("bad batch")
				}
				env = batch[0]
			} else {
				if json.Unmarshal(b, &env) != nil {
					t.Fatal("bad envelope")
				}
			}
			var q string
			_ = json.Unmarshal(env["query"], &q)
			if _, e := parseGQL(q); e != nil {
				t.Fatal(e)
			}
			assertReproducible(t, m, ex)
		})
	}
}
func TestGraphQLNonGraphQLAndSelection(t *testing.T) {
	m := &GraphQLMutator{EnabledOps: []string{"field_injection"}}
	for _, body := range []string{`{"name":"ordinary-json"}`, `{"query":123}`, `null`, `[]`, `{"query":"not graphql"}`} {
		ex := protocolExchange("application/json", body)
		r := m.Mutate(ex, newRNG(2), 1)
		assertMutationEvidence(t, ex, r)
		if r.Status != MutationSkipped {
			t.Fatal("non-GraphQL mutated")
		}
	}
	ex := protocolExchange("application/json", `{"query":"query A { a } query B { b }", "operationName":"B"}`)
	r := m.Mutate(ex, newRNG(2), 1)
	out := string(protocolBody(t, r.Exchange))
	if !strings.Contains(out, "query A { a } query B { b  _ffuuzzMissingField") {
		t.Fatalf("wrong operation: %s", out)
	}
}
