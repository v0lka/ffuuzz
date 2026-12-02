package mutate

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/mail"
	"strconv"
	"strings"
	"sync"

	"ffuuzz/internal/model"
)

// GrammarAwareStringMutator generates from BNF productions and replaces one
// scalar span without rewriting the surrounding JSON document.
type GrammarAwareStringMutator struct {
	MaxBodyLen     int
	EnabledOps     []string
	BNF            string // optional user grammar, one rule per line; quoted terminals
	StartRule      string
	compiled       *BNFGrammar
	compiledSource string
}

// Pipeline construction freezes custom grammar data for concurrent workers.
func prepareGrammarMutator(m *GrammarAwareStringMutator) *GrammarAwareStringMutator {
	if m.BNF != "" {
		m.compiled, _ = ParseBNF(m.BNF)
		m.compiledSource = m.BNF
	}
	return m
}

// The built-in grammar is immutable and shared instead of parsed for every case.
var builtinStringGrammar = sync.OnceValue(func() *BNFGrammar {
	g, _ := ParseBNF(defaultStringBNF)
	return g
})

var allGrammarOps = []string{"json_value", "email", "json_document", "custom"}

const defaultStringBNF = `
<email> ::= <local> "@" <domain>
<local> ::= "ffz'+probe" | "'or'1'='1" | "ffz${7*7}"
<domain> ::= "example.invalid"
<value> ::= "' OR '1'='1" | "{{7*7}}" | "ffz\u0000boundary" | "__invalid_enum__"
<document> ::= "{\"count\":-1,\"enabled\":\"not-a-boolean\",\"role\":\"__invalid_role__\"}"
`

func (m *GrammarAwareStringMutator) Mutate(ex model.Exchange, rng *rand.Rand, _ float64) MutationResult {
	if rng == nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	ops := resolveOps(m.EnabledOps, allGrammarOps)
	var applicable []string
	for _, op := range ops {
		if op != "custom" || m.BNF != "" {
			applicable = append(applicable, op)
		}
	}
	if len(applicable) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	op := applicable[rng.Intn(len(applicable))]
	rule := "value"
	switch op {
	case "email":
		rule = "email"
	case "json_document":
		rule = "document"
	case "custom":
		rule = m.StartRule
		if rule == "" {
			rule = "start"
		}
	}
	g := builtinStringGrammar()
	if op == "custom" {
		g = m.compiled
		// Direct callers may change public options between calls; never reuse stale rules.
		if m.compiledSource != m.BNF {
			var err error
			g, err = ParseBNF(m.BNF)
			if err != nil {
				return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
			}
		}
	}
	value, err := g.Generate(rule, rng, 32, bodyBudget(m.MaxBodyLen))
	if err != nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	if op == "email" {
		if a, err := mail.ParseAddress(value); err != nil || a.Address != value {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
	}
	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !isJSONType(contentType(ex)) || !ok {
		if op != "email" {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		out := cloneExchange(ex)
		var keys []string
		for _, k := range mapKeys(ex.Request.Headers) {
			if strings.EqualFold(k, "From") || strings.EqualFold(k, "Reply-To") || strings.EqualFold(k, "X-User-Email") {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		out.Request.Headers[keys[rng.Intn(len(keys))]] = []string{value}
		return describeMutation(ex, out, "grammar", op, "raw")
	}
	if op == "json_document" {
		if !json.Valid([]byte(value)) {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		return bodyMutation(ex, body, []byte(value), "grammar", op, "raw", m.MaxBodyLen)
	}
	if !json.Valid(body) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	parser := jsonSpanParser{body: body}
	root, err := parser.parse("", 0)
	if err != nil {
		return mutationOutcome(ex, MutationSkipped, err.Error())
	}
	// Keep sorted-key selection deterministic while retaining original byte spans.
	byPointer := make(map[string]*jsonSpan, len(parser.nodes))
	for _, node := range parser.nodes {
		byPointer[node.pointer] = node
	}
	var candidates []*jsonSpan
	var walk func(*jsonSpan, string, int)
	walk = func(node *jsonSpan, key string, depth int) {
		if depth > 64 {
			return
		}
		switch x := node.value.(type) {
		case string:
			if op != "email" || strings.Contains(x, "@") || strings.Contains(strings.ToLower(key), "email") {
				candidates = append(candidates, node)
			}
		case map[string]any:
			for _, k := range mapKeys(x) {
				walk(byPointer[node.pointer+"/"+escapeJSONPointer(k)], k, depth+1)
			}
		case []any:
			for i := range x {
				walk(byPointer[node.pointer+"/"+strconv.Itoa(i)], key, depth+1)
			}
		}
	}
	walk(root, "", 0)
	if len(candidates) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	node := candidates[rng.Intn(len(candidates))]
	replacement, err := json.Marshal(value)
	if err != nil {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	if len(body)-(node.end-node.start)+len(replacement) > bodyBudget(m.MaxBodyLen) {
		return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
	}
	out := make([]byte, 0, len(body)-(node.end-node.start)+len(replacement))
	out = append(out, body[:node.start]...)
	out = append(out, replacement...)
	out = append(out, body[node.end:]...)
	return bodyMutation(ex, body, out, "grammar", op, "raw", m.MaxBodyLen)
}

type bnfSymbol struct {
	text      string
	reference bool
}

// BNFGrammar supports alternatives, quoted terminals and <nonterminal> references.
// Recursion is allowed, but nonproductive grammars and exceeded budgets fail.
type BNFGrammar struct {
	rules   map[string][][]bnfSymbol
	heights map[string]int
}

// ValidateStart rejects missing and nonproductive start rules before a campaign
// is accepted. Generation has independent depth, byte and expansion budgets.
func (g *BNFGrammar) ValidateStart(start string) error {
	start = strings.TrimSuffix(strings.TrimPrefix(start, "<"), ">")
	if g == nil {
		return fmt.Errorf("missing grammar")
	}
	heights := g.heights
	if h, ok := heights[start]; !ok || h > 32 {
		return fmt.Errorf("unknown or nonproductive grammar start rule")
	}
	return nil
}

// ParseBNF parses a bounded subset of BNF productions and alternatives.
func ParseBNF(source string) (*BNFGrammar, error) {
	if len(source) > 65536 {
		return nil, fmt.Errorf("BNF source limit")
	}
	g := &BNFGrammar{rules: map[string][][]bnfSymbol{}}
	for lineNo, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lhs, rhs, ok := strings.Cut(line, "::=")
		lhs = strings.TrimSpace(lhs)
		if !ok || len(lhs) < 3 || lhs[0] != '<' || lhs[len(lhs)-1] != '>' {
			return nil, fmt.Errorf("BNF line %d: expected <rule> ::=", lineNo+1)
		}
		name := lhs[1 : len(lhs)-1]
		if _, exists := g.rules[name]; exists {
			return nil, fmt.Errorf("duplicate BNF rule %q", name)
		}
		alternatives := [][]bnfSymbol{{}}
		for i := 0; i < len(rhs); {
			if rhs[i] == ' ' || rhs[i] == '\t' || rhs[i] == '\r' {
				i++
				continue
			}
			switch rhs[i] {
			case '|':
				alternatives = append(alternatives, []bnfSymbol{})
				i++
			case '<':
				end := strings.IndexByte(rhs[i:], '>')
				if end < 2 {
					return nil, fmt.Errorf("bad nonterminal")
				}
				alternatives[len(alternatives)-1] = append(alternatives[len(alternatives)-1], bnfSymbol{rhs[i+1 : i+end], true})
				i += end + 1
			case '"':
				start := i
				i++
				closed := false
				for i < len(rhs) {
					if rhs[i] == '\\' {
						i += 2
						continue
					}
					if rhs[i] == '"' {
						i++
						closed = true
						break
					}
					i++
				}
				if !closed || i > len(rhs) {
					return nil, fmt.Errorf("unterminated terminal")
				}
				s, err := strconv.Unquote(rhs[start:i])
				if err != nil {
					return nil, err
				}
				alternatives[len(alternatives)-1] = append(alternatives[len(alternatives)-1], bnfSymbol{text: s})
			default:
				return nil, fmt.Errorf("BNF line %d: expected terminal or reference", lineNo+1)
			}
		}
		g.rules[name] = alternatives
		if len(g.rules) > 256 {
			return nil, fmt.Errorf("too many BNF rules")
		}
	}
	if len(g.rules) == 0 {
		return nil, fmt.Errorf("empty BNF grammar")
	}
	for _, alts := range g.rules {
		for _, symbols := range alts {
			for _, s := range symbols {
				if s.reference {
					if _, ok := g.rules[s.text]; !ok {
						return nil, fmt.Errorf("undefined BNF rule %q", s.text)
					}
				}
			}
		}
	}
	// Minimum terminating depths depend only on these immutable productions.
	g.heights = g.expansionHeights()
	return g, nil
}

func (g *BNFGrammar) Generate(start string, rng *rand.Rand, maxDepth, maxBytes int) (string, error) {
	start = strings.TrimSuffix(strings.TrimPrefix(start, "<"), ">")
	if g == nil || rng == nil || maxDepth <= 0 || maxBytes <= 0 {
		return "", fmt.Errorf("invalid generation options")
	}
	if _, ok := g.rules[start]; !ok {
		return "", fmt.Errorf("unknown start rule %q", start)
	}
	maxDepth = bounded(maxDepth, 32, 64)
	maxBytes = bounded(maxBytes, 4096, defaultBodyBudget)
	// Minimum expansion heights identify nonproductive cycles and allow choosing
	// a terminating production as the depth budget approaches exhaustion.
	heights := g.heights
	if heights[start] > maxDepth {
		return "", fmt.Errorf("nonproductive grammar or depth budget")
	}
	var b strings.Builder
	expansions := 0
	var emit func(string, int) error
	emit = func(name string, remaining int) error {
		expansions++
		if expansions > 4096 {
			return fmt.Errorf("BNF expansion budget")
		}
		var viable [][]bnfSymbol
		for _, symbols := range g.rules[name] {
			ok := true
			for _, s := range symbols {
				if s.reference && heights[s.text] >= remaining {
					ok = false
					break
				}
			}
			if ok {
				viable = append(viable, symbols)
			}
		}
		if len(viable) == 0 {
			return fmt.Errorf("BNF depth budget")
		}
		for _, s := range viable[rng.Intn(len(viable))] {
			if s.reference {
				if err := emit(s.text, remaining-1); err != nil {
					return err
				}
			} else {
				if b.Len()+len(s.text) > maxBytes {
					return fmt.Errorf("BNF byte budget")
				}
				b.WriteString(s.text)
			}
		}
		return nil
	}
	if err := emit(start, maxDepth); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (g *BNFGrammar) expansionHeights() map[string]int {
	heights := map[string]int{}
	for name := range g.rules {
		heights[name] = 1000000
	}
	for pass := 0; pass < len(g.rules)+1; pass++ {
		changed := false
		for name, alts := range g.rules {
			for _, symbols := range alts {
				h := 1
				for _, s := range symbols {
					if s.reference && heights[s.text]+1 > h {
						h = heights[s.text] + 1
					}
				}
				if h < heights[name] {
					heights[name] = h
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	return heights
}
