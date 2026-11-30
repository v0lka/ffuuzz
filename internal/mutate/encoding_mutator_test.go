package mutate

import (
	"bytes"
	"net/url"
	"testing"
	"unicode/utf8"
)

func TestEncodingProtocolOperators(t *testing.T) {
	for _, op := range allEncodingOps {
		t.Run(op, func(t *testing.T) {
			ex := protocolExchange("application/json", `{"value":"hello"}`)
			m := &EncodingMutator{EnabledOps: []string{op}, AllowMalformed: true}
			r := m.Mutate(ex, newRNG(2), 1)
			if len(r.Operators) != 1 {
				t.Fatal("not applied")
			}
			b := protocolBody(t, r.Exchange)
			if op == "overlong_utf8" && utf8.Valid(b) {
				t.Fatal("overlong wire bytes were normalized")
			}
			if op == "mixed_utf8_utf16" && !bytes.Contains(b, []byte{0xff, 0xfe}) {
				t.Fatal("UTF16 bytes missing")
			}
			assertReproducible(t, m, ex)
		})
	}
}
func TestEncodingQueryHasExactlyTwoLayers(t *testing.T) {
	ex := protocolExchange("text/plain", "")
	ex.Request.Query = "v=one%2Ftwo"
	m := &EncodingMutator{EnabledOps: []string{"double_url"}}
	r := m.Mutate(ex, newRNG(1), 1)
	values, e := url.ParseQuery(r.Exchange.Request.Query)
	if e != nil {
		t.Fatal(e)
	}
	twice, e := url.QueryUnescape(values.Get("v"))
	if e != nil || twice != "one/two/ffz" {
		t.Fatalf("wrong encoding count: %q %v", twice, e)
	}
}
