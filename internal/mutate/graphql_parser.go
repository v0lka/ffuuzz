package mutate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Parse executable GraphQL while retaining source byte offsets.
type gqlToken struct {
	text       string
	start, end int
	kind       byte
}
type gqlField struct {
	name                  string
	start, nameStart, end int
	child                 *gqlSet
}
type gqlSet struct {
	start, end int
	fields     []gqlField
}
type gqlOperation struct {
	name string
	set  *gqlSet
}
type gqlDocument struct{ operations []gqlOperation }
type gqlParser struct {
	tokens     []gqlToken
	pos, depth int
}

var gqlNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?`)

func gqlNameStart(b byte) bool { return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
func gqlLex(s string) ([]gqlToken, error) {
	if len(s) > defaultBodyBudget || !utf8.ValidString(s) {
		return nil, fmt.Errorf("invalid GraphQL input")
	}
	var out []gqlToken
	for i := 0; i < len(s); {
		if len(out) > 20000 {
			return nil, fmt.Errorf("token limit")
		}
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' {
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "\xef\xbb\xbf") {
			i += 3
			continue
		}
		if c == '#' {
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
			}
			continue
		}
		start := i
		kind := byte('p')
		switch {
		case gqlNameStart(c):
			kind = 'n'
			i++
			for i < len(s) && (gqlNameStart(s[i]) || s[i] >= '0' && s[i] <= '9') {
				i++
			}
		case c == '"':
			kind = 's'
			if strings.HasPrefix(s[i:], `"""`) {
				i += 3
				closed := false
				for i < len(s) {
					if strings.HasPrefix(s[i:], `\"""`) {
						i += 4
						continue
					}
					if strings.HasPrefix(s[i:], `"""`) {
						i += 3
						closed = true
						break
					}
					if s[i] < 0x20 && s[i] != '\n' && s[i] != '\r' && s[i] != '\t' {
						return nil, fmt.Errorf("block string control byte")
					}
					i++
				}
				if !closed {
					return nil, fmt.Errorf("unterminated block string")
				}
			} else {
				i++
				closed := false
				for i < len(s) {
					if s[i] == '\\' {
						i += 2
						continue
					}
					if s[i] == '"' {
						i++
						closed = true
						break
					}
					i++
				}
				if !closed || i > len(s) {
					return nil, fmt.Errorf("unterminated string")
				}
				var v string
				if json.Unmarshal([]byte(s[start:i]), &v) != nil {
					return nil, fmt.Errorf("invalid string")
				}
			}
		case c == '-' || c >= '0' && c <= '9':
			kind = 'v'
			number := gqlNumber.FindString(s[i:])
			if number == "" {
				return nil, fmt.Errorf("invalid number")
			}
			i += len(number)
			if i < len(s) && (gqlNameStart(s[i]) || s[i] == '.' || s[i] >= '0' && s[i] <= '9') {
				return nil, fmt.Errorf("invalid number suffix")
			}
		case strings.HasPrefix(s[i:], "..."):
			i += 3
		case strings.ContainsRune("!$():=@[]{|}&", rune(c)):
			i++
		default:
			return nil, fmt.Errorf("unexpected byte at %d", i)
		}
		out = append(out, gqlToken{s[start:i], start, i, kind})
	}
	out = append(out, gqlToken{"", len(s), len(s), 'e'})
	return out, nil
}
func parseGQL(s string) (*gqlDocument, error) {
	tokens, err := gqlLex(s)
	if err != nil {
		return nil, err
	}
	p := gqlParser{tokens: tokens}
	d := &gqlDocument{}
	for p.peek() != "" {
		switch p.peek() {
		case "fragment":
			p.pos++
			n, err := p.name()
			if err != nil || n == "on" {
				return nil, fmt.Errorf("invalid fragment")
			}
			if err = p.expect("on"); err != nil {
				return nil, err
			}
			if _, err = p.name(); err != nil {
				return nil, err
			}
			if err = p.directives(); err != nil {
				return nil, err
			}
			if _, err = p.selection(); err != nil {
				return nil, err
			}
		case "{":
			set, err := p.selection()
			if err != nil {
				return nil, err
			}
			d.operations = append(d.operations, gqlOperation{set: set})
		case "query", "mutation", "subscription":
			p.pos++
			op := gqlOperation{}
			if p.tokens[p.pos].kind == 'n' {
				op.name, _ = p.name()
			}
			if p.take("(") {
				count := 0
				for p.peek() != ")" {
					if err = p.expect("$"); err != nil {
						return nil, err
					}
					if _, err = p.name(); err != nil {
						return nil, err
					}
					if err = p.expect(":"); err != nil {
						return nil, err
					}
					if err = p.typ(); err != nil {
						return nil, err
					}
					if p.take("=") {
						if err = p.value(false); err != nil {
							return nil, err
						}
					}
					if err = p.directives(); err != nil {
						return nil, err
					}
					count++
				}
				if count == 0 {
					return nil, fmt.Errorf("empty variables")
				}
				p.pos++
			}
			if err = p.directives(); err != nil {
				return nil, err
			}
			op.set, err = p.selection()
			if err != nil {
				return nil, err
			}
			d.operations = append(d.operations, op)
		default:
			return nil, fmt.Errorf("expected executable definition")
		}
	}
	if len(d.operations) == 0 {
		return nil, fmt.Errorf("no operations")
	}
	return d, nil
}
func (p *gqlParser) peek() string { return p.tokens[p.pos].text }
func (p *gqlParser) take(s string) bool {
	if p.peek() == s {
		p.pos++
		return true
	}
	return false
}
func (p *gqlParser) expect(s string) error {
	if !p.take(s) {
		return fmt.Errorf("expected %s at token %d", s, p.pos)
	}
	return nil
}
func (p *gqlParser) name() (string, error) {
	t := p.tokens[p.pos]
	if t.kind != 'n' {
		return "", fmt.Errorf("expected name")
	}
	p.pos++
	return t.text, nil
}
func (p *gqlParser) enter() error {
	p.depth++
	if p.depth > 128 {
		return fmt.Errorf("GraphQL depth limit")
	}
	return nil
}
func (p *gqlParser) typ() error {
	if err := p.enter(); err != nil {
		return err
	}
	defer func() { p.depth-- }()
	if p.take("[") {
		if err := p.typ(); err != nil {
			return err
		}
		if err := p.expect("]"); err != nil {
			return err
		}
	} else {
		if _, err := p.name(); err != nil {
			return err
		}
	}
	p.take("!")
	return nil
}
func (p *gqlParser) value(vars bool) error {
	if err := p.enter(); err != nil {
		return err
	}
	defer func() { p.depth-- }()
	switch p.peek() {
	case "$":
		if !vars {
			return fmt.Errorf("variable in constant")
		}
		p.pos++
		_, err := p.name()
		return err
	case "[":
		p.pos++
		for p.peek() != "]" {
			if err := p.value(vars); err != nil {
				return err
			}
		}
		p.pos++
		return nil
	case "{":
		p.pos++
		for p.peek() != "}" {
			if _, err := p.name(); err != nil {
				return err
			}
			if err := p.expect(":"); err != nil {
				return err
			}
			if err := p.value(vars); err != nil {
				return err
			}
		}
		p.pos++
		return nil
	default:
		k := p.tokens[p.pos].kind
		if k != 'n' && k != 's' && k != 'v' {
			return fmt.Errorf("expected value")
		}
		p.pos++
		return nil
	}
}
func (p *gqlParser) args() error {
	if !p.take("(") {
		return nil
	}
	count := 0
	for p.peek() != ")" {
		if _, err := p.name(); err != nil {
			return err
		}
		if err := p.expect(":"); err != nil {
			return err
		}
		if err := p.value(true); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("empty arguments")
	}
	p.pos++
	return nil
}
func (p *gqlParser) directives() error {
	for p.take("@") {
		if _, err := p.name(); err != nil {
			return err
		}
		if err := p.args(); err != nil {
			return err
		}
	}
	return nil
}
func (p *gqlParser) selection() (*gqlSet, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	set := &gqlSet{start: p.tokens[p.pos].start}
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	for p.peek() != "}" {
		f := gqlField{start: p.tokens[p.pos].start, nameStart: p.tokens[p.pos].start}
		if p.take("...") {
			inline := false
			if p.take("on") {
				if _, err := p.name(); err != nil {
					return nil, err
				}
				inline = true
			} else if p.peek() == "@" || p.peek() == "{" {
				inline = true
			} else {
				if _, err := p.name(); err != nil {
					return nil, err
				}
			}
			if err := p.directives(); err != nil {
				return nil, err
			}
			if inline {
				c, err := p.selection()
				if err != nil {
					return nil, err
				}
				f.child = c
			}
		} else {
			n, err := p.name()
			if err != nil {
				return nil, err
			}
			f.name = n
			if p.take(":") {
				f.nameStart = p.tokens[p.pos].start
				f.name, err = p.name()
				if err != nil {
					return nil, err
				}
			}
			if err = p.args(); err != nil {
				return nil, err
			}
			if err = p.directives(); err != nil {
				return nil, err
			}
			if p.peek() == "{" {
				f.child, err = p.selection()
				if err != nil {
					return nil, err
				}
			}
		}
		f.end = p.tokens[p.pos-1].end
		set.fields = append(set.fields, f)
	}
	if len(set.fields) == 0 {
		return nil, fmt.Errorf("empty selection set")
	}
	set.end = p.tokens[p.pos].end
	p.pos++
	return set, nil
}
