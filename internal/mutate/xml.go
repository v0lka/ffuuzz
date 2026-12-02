package mutate

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math/rand"
	"regexp"
	"strings"

	"ffuuzz/internal/model"
)

type XMLMutator struct {
	MaxURLLen  int
	MaxHdrLen  int
	MaxBodyLen int
	EnabledOps []string
	XXEURI     string
}

var allXMLOps = []string{"element_duplicate", "attribute_mutate", "namespace_rebind", "cdata_boundary", "xxe", "entity_expansion"}
var xmlAttrRE = regexp.MustCompile(`([A-Za-z_:][A-Za-z0-9_.:-]*)\s*=\s*("[^"]*"|'[^']*')`)

type xmlSpan struct {
	start, openEnd, closeStart, end, parent int
	name                                    string
	selfClosing                             bool
}

func (m *XMLMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ops := resolveOps(m.EnabledOps, allXMLOps)

	if r, stop := mutationGuard(ex, rng, intensity, ops, allXMLOps); stop {
		return r
	}
	if !isXMLContentType(firstHeaderValue(ex.Request.Headers, "Content-Type")) {
		return mutationOutcome(ex, MutationSkipped, "non_xml_content_type")
	}
	body, ok := decodedBody(ex, m.MaxBodyLen)
	if !ok {
		return mutationOutcome(ex, MutationSkipped, "invalid_truncated_or_oversized_body")
	}
	if len(body) == 0 {
		return mutationOutcome(ex, MutationSkipped, "empty_body")
	}
	spans, ok := xmlSpans(body)
	if !ok {
		return mutationOutcome(ex, MutationGenerationError, "invalid_or_unsupported_xml")
	}
	// Reuse the validated body and spans.
	return checkedMutation(ex, m.mutate(ex, rng, ops, body, spans), m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}

func (m *XMLMutator) mutate(ex model.Exchange, rng *rand.Rand, ops []string, body []byte, spans []xmlSpan) MutationResult {
	op := ops[rng.Intn(len(ops))]
	text := string(body)
	out := text
	switch op {
	case "element_duplicate":
		if len(spans) < 2 {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		n := spans[1+rng.Intn(len(spans)-1)]
		out = text[:n.end] + text[n.start:n.end] + text[n.end:]
	case "attribute_mutate", "namespace_rebind":
		type attr struct{ start, end int }
		var candidates []attr
		for _, n := range spans {
			tag := text[n.start:n.openEnd]
			for _, a := range xmlAttrRE.FindAllStringSubmatchIndex(tag, -1) {
				name := tag[a[2]:a[3]]
				ns := name == "xmlns" || strings.HasPrefix(name, "xmlns:")
				if (op == "namespace_rebind") == ns {
					candidates = append(candidates, attr{n.start + a[4] + 1, n.start + a[5] - 1})
				}
			}
		}
		value := "ffz_" + randomAlphaNum(rng, 10)
		if op == "namespace_rebind" {
			value = "urn:ffuuzz:" + value
		}
		if len(candidates) > 0 {
			a := candidates[rng.Intn(len(candidates))]
			out = text[:a.start] + value + text[a.end:]
		} else {
			n := spans[rng.Intn(len(spans))]
			p := n.openEnd - 1
			if n.selfClosing {
				p--
			}
			name := "ffz"
			if op == "namespace_rebind" {
				name = "xmlns"
			}
			out = text[:p] + ` ` + name + `="` + value + `"` + text[p:]
		}
	case "cdata_boundary":
		n := spans[rng.Intn(len(spans))]
		out = xmlInsert(text, n, `<![CDATA[ffz_]]]]><![CDATA[><probe/>]]>`)
	case "xxe", "entity_expansion":
		root := spans[0]
		decl := ""
		entity := "ffz_external"
		if op == "xxe" {
			uri := m.XXEURI
			if uri == "" {
				uri = "http://example.invalid/ffuuzz-xxe"
			}
			if strings.ContainsAny(uri, "\"'<>\r\n\x00") {
				return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
			}
			decl = fmt.Sprintf(`<!DOCTYPE %s [<!ENTITY %s SYSTEM "%s">]>`, root.name, entity, uri)
		} else {
			entity = "ffz3"
			decl = fmt.Sprintf(`<!DOCTYPE %s [<!ENTITY ffz0 "ffz"><!ENTITY ffz1 "&ffz0;&ffz0;&ffz0;&ffz0;"><!ENTITY ffz2 "&ffz1;&ffz1;&ffz1;&ffz1;"><!ENTITY ffz3 "&ffz2;&ffz2;&ffz2;&ffz2;">]>`, root.name)
		}
		out = xmlInsert(text, root, "&"+entity+";")
		out = out[:root.start] + decl + out[root.start:]
	default:
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	// Undefined external entities are intentionally not parsed a second time.
	if op != "xxe" && op != "entity_expansion" {
		if _, ok := xmlSpans([]byte(out)); !ok {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
	}
	return bodyMutation(ex, body, []byte(out), "xml", op, "semantic", m.MaxBodyLen)
}
func xmlInsert(text string, n xmlSpan, insert string) string {
	if n.selfClosing {
		return text[:n.openEnd-2] + ">" + insert + "</" + n.name + ">" + text[n.openEnd:]
	}
	return text[:n.openEnd] + insert + text[n.openEnd:]
}
func isXMLContentType(value string) bool {
	ex := model.Exchange{Request: model.RequestData{Headers: map[string][]string{"Content-Type": {value}}}}
	t := contentType(ex)
	return t == "application/xml" || t == "text/xml" || t == "application/soap+xml" || strings.HasPrefix(t, "application/") && strings.HasSuffix(t, "+xml")
}

func xmlSpans(body []byte) ([]xmlSpan, bool) {
	d := xml.NewDecoder(bytes.NewReader(body))
	var spans []xmlSpan
	var stack []int
	roots := 0
	for count := 0; count < 20000; count++ {
		start := int(d.InputOffset())
		tok, err := d.RawToken()
		end := int(d.InputOffset())
		if err == io.EOF {
			return spans, len(stack) == 0 && roots == 1
		}
		if err != nil {
			return nil, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) >= 128 {
				return nil, false
			}
			attrs := map[xml.Name]bool{}
			for _, a := range t.Attr {
				if attrs[a.Name] {
					return nil, false
				}
				attrs[a.Name] = true
			}
			name := t.Name.Local
			if t.Name.Space != "" {
				name = t.Name.Space + ":" + name
			}
			parent := -1
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			} else {
				roots++
			}
			if roots > 1 {
				return nil, false
			}
			self := end >= 2 && string(body[end-2:end]) == "/>"
			spans = append(spans, xmlSpan{start: start, openEnd: end, parent: parent, name: name, selfClosing: self})
			stack = append(stack, len(spans)-1)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, false
			}
			idx := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			name := t.Name.Local
			if t.Name.Space != "" {
				name = t.Name.Space + ":" + name
			}
			if spans[idx].name != name {
				return nil, false
			}
			spans[idx].closeStart = start
			spans[idx].end = end
		case xml.Directive:
			// Existing DTDs are not interpreted, concatenated or expanded locally.
			return nil, false
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, false
			}
		}
	}
	return nil, false
}
