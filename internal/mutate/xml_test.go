package mutate


import (
	"math/rand"
	"strings"
	"testing"
)

func TestXMLProtocolOperators(t *testing.T) {
	fixture := `<?xml version="1.0"?><soap:Envelope xmlns:soap="urn:soap"><soap:Body><request id="7">ok</request></soap:Body></soap:Envelope>`
	for _, op := range allXMLOps {
		t.Run(op, func(t *testing.T) {
			m := &XMLMutator{EnabledOps: []string{op}, MaxBodyLen: 4096}
			ex := protocolExchange("application/soap+xml; charset=utf-8", fixture)
			r := m.Mutate(ex, rand.New(rand.NewSource(1)), 1)
			if len(r.Operators) != 1 || r.Operators[0] != "xml:"+op {
				t.Fatalf("not applied: %v", r.Operators)
			}
			out := string(protocolBody(t, r.Exchange))
			if !strings.Contains(out, "soap:Envelope") || !strings.HasPrefix(out, `<?xml`) {
				t.Fatal("SOAP/prolog lost")
			}
			if op != "xxe" && op != "entity_expansion" {
				if _, ok := xmlSpans([]byte(out)); !ok {
					t.Fatal("invalid XML")
				}
			} else if !strings.Contains(out, "<!DOCTYPE soap:Envelope") {
				t.Fatal("wrong DTD root")
			}
			assertReproducible(t, m, ex)
		})
	}
}
func TestXMLSelfClosingAndBudgets(t *testing.T) {
	for _, op := range []string{"xxe", "entity_expansion", "namespace_rebind", "cdata_boundary"} {
		t.Run(op, func(t *testing.T) {
			m := &XMLMutator{EnabledOps: []string{op}}
			r := m.Mutate(protocolExchange("text/xml", "<root/>"), newRNG(3), 1)
			if len(r.Operators) == 0 {
				t.Fatal("self-closing root not handled")
			}
			m.MaxBodyLen = 7
			r = m.Mutate(protocolExchange("text/xml", "<root/>"), newRNG(3), 1)
			if len(r.Operators) != 0 {
				t.Fatal("budget ignored")
			}
		})
	}
	for _, body := range []string{"<a><b></a>", "<a/><b/>", `<!DOCTYPE a [<!ENTITY e "x">]><a>&e;</a>`, strings.Repeat("<a>", 130) + strings.Repeat("</a>", 130)} {
		if _, ok := xmlSpans([]byte(body)); ok {
			t.Fatal("invalid/unsupported XML accepted")
		}
	}
}
