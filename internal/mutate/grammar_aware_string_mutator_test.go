package mutate

import (
	"encoding/json"
	"net/mail"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestGrammarProtocolOperators(t *testing.T) {
	for _, op := range allGrammarOps {
		t.Run(op, func(t *testing.T) {
			ex := protocolExchange("application/json", `{"email":"a@example.invalid","name":"before","n":9007199254740993}`)
			m := &GrammarAwareStringMutator{EnabledOps: []string{op}, BNF: `<start> ::= "custom-invalid"`}
			r := m.Mutate(ex, newRNG(2), 1)
			assertMutationEvidence(t, ex, r)
			if len(r.Operators) != 1 {
				t.Fatal("not applied")
			}
			b := protocolBody(t, r.Exchange)
			if !json.Valid(b) {
				t.Fatal("broken JSON")
			}
			if op != "json_document" && !strings.Contains(string(b), "9007199254740993") {
				t.Fatal("precision lost")
			}
			if op == "email" {
				var doc map[string]json.RawMessage
				_ = json.Unmarshal(b, &doc)
				var email string
				_ = json.Unmarshal(doc["email"], &email)
				if _, e := mail.ParseAddress(email); e != nil {
					t.Fatalf("invalid email: %q", email)
				}
			}
			assertReproducible(t, m, ex)
		})
	}
}
func TestBNFRecursionAndBudgets(t *testing.T) {
	g, e := ParseBNF(`<start> ::= "(" <start> ")" | "x"`)
	if e != nil {
		t.Fatal(e)
	}
	for seed := int64(0); seed < 40; seed++ {
		s, e := g.Generate("start", newRNG(seed), 5, 64)
		if e != nil || len(s) > 9 {
			t.Fatalf("budget: %q %v", s, e)
		}
	}
	for _, source := range []string{`<s> ::= <missing>`, `s ::= "x"`, `<s> ::= "unterminated`} {
		if _, e := ParseBNF(source); e == nil {
			t.Fatal("invalid grammar accepted")
		}
	}
	g, e = ParseBNF(`<s> ::= <s>`)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = g.Generate("s", newRNG(1), 5, 64); e == nil {
		t.Fatal("nonproductive grammar accepted")
	}
}

// Precompilation preserves seeded choices and leaves shared grammar state immutable.
func TestPreparedGrammarPreservesSeededMutations(t *testing.T) {
	for _, source := range []string{"", `<start> ::= "alpha" | "beta"`} {
		prepared := prepareGrammarMutator(&GrammarAwareStringMutator{BNF: source})
		direct := &GrammarAwareStringMutator{BNF: source}
		ex := protocolExchange("application/json", `{"email":"a@example.invalid","name":"before"}`)
		var wg sync.WaitGroup
		for seed := int64(0); seed < 32; seed++ {
			wg.Go(func() {
				a := prepared.Mutate(ex, newRNG(seed), 1)
				b := direct.Mutate(ex, newRNG(seed), 1)
				if !reflect.DeepEqual(a, b) {
					t.Error("compiled grammar changed a seeded mutation", seed)
				}
			})
		}
		wg.Wait()
	}
}
