package mutate

import "testing"

func TestCORSProtocolOperators(t *testing.T) {
	for _, op := range allCORSOps {
		t.Run(op, func(t *testing.T) {
			ex := protocolExchange("application/json", `{"a":1}`)
			ex.Request.Headers["origin"] = []string{"https://trusted.example"}
			m := &CORSMutator{EnabledOps: []string{op}}
			r := m.Mutate(ex, newRNG(1), 1)
			if len(r.Operators) != 1 {
				t.Fatal("not applied")
			}
			if op == "preflight" && (r.Exchange.Request.Method != "OPTIONS" || r.Exchange.Request.BodyB64 != "" || firstHeaderValue(r.Exchange.Request.Headers, "Access-Control-Request-Method") != "POST") {
				t.Fatal("invalid preflight")
			}
			assertReproducible(t, m, ex)
		})
	}
}
