package mutate

import (
	"math/rand"
	"testing"
)

func FuzzProtocolMutatorsNoPanic(f *testing.F) {
	f.Add("application/json", `{"query":"{ user { id } }"}`, int64(1))
	f.Add("application/json", `{"operationName":"Q","variables":{"id":1},"query":"query Q {user{id}}","keep":"\u0061"}`, int64(4))
	f.Add("application/json", `[{"query":"{user{id}}","variables":{"id":1},"n":1e0},{"query":"{user{id}}","keep":"\u0061"}]`, int64(5))
	f.Add("application/json", `{"query":"{user{id}}","route":1,"route":2}`, int64(6))
	f.Add("text/xml", `<r a="1">text</r>`, int64(2))
	f.Add("multipart/form-data; boundary=x", "--x--\r\n", int64(3))
	f.Fuzz(func(t *testing.T, ct, body string, seed int64) {
		if len(body) > 8192 || len(ct) > 256 {
			return
		}
		ex := protocolExchange(ct, body)
		list := []ExchangeMutator{&XMLMutator{MaxBodyLen: 16384}, &MultipartMutator{MaxBodyLen: 16384}, &GraphQLMutator{MaxBodyLen: 16384}, &AuthMutator{MaxBodyLen: 16384}, &CORSMutator{}, &EncodingMutator{MaxBodyLen: 16384}, &GrammarAwareStringMutator{MaxBodyLen: 16384}}
		for _, m := range list {
			r := m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
			if len(r.Operators) > 0 && len(protocolBody(t, r.Exchange)) > 16384 {
				t.Fatal("body budget exceeded")
			}
		}
	})
}
