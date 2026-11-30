package mutate

import (
	"encoding/base64"
	"math/rand"
	"reflect"
	"sync"
	"testing"

	"ffuuzz/internal/model"
)

func protocolExchange(ct, body string) model.Exchange {
	return model.Exchange{Request: model.RequestData{Method: "POST", Path: "/test", Headers: map[string][]string{"cOnTeNt-TyPe": {ct}, "X-Unrelated": {"keep"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}, Response: model.ResponseData{Headers: map[string][]string{"X-Response": {"keep"}}}}
}
func protocolBody(t *testing.T, ex model.Exchange) []byte {
	t.Helper()
	b, e := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func assertReproducible(t *testing.T, m ExchangeMutator, ex model.Exchange) {
	t.Helper()
	original := cloneExchange(ex)
	for seed := int64(0); seed < 12; seed++ {
		a := m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
		b := m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d is not reproducible", seed)
		}
		if !reflect.DeepEqual(ex, original) {
			t.Fatal("mutator changed input")
		}
		if a.Exchange.Request.Headers != nil {
			a.Exchange.Request.Headers["X-Unrelated"] = []string{"changed"}
			if !reflect.DeepEqual(ex, original) {
				t.Fatal("header alias")
			}
		}
	}
}

var (
	_ ExchangeMutator = (*XMLMutator)(nil)
	_ ExchangeMutator = (*MultipartMutator)(nil)
	_ ExchangeMutator = (*GraphQLMutator)(nil)
	_ ExchangeMutator = (*AuthMutator)(nil)
	_ ExchangeMutator = (*CORSMutator)(nil)
	_ ExchangeMutator = (*EncodingMutator)(nil)
	_ ExchangeMutator = (*GrammarAwareStringMutator)(nil)
)

func TestPipelineProtocolReproducibility(t *testing.T) {
	p := NewPipeline(DefaultConfig(), PipelineResources{})
	fixtures := []model.Exchange{
		protocolExchange("application/xml", `<?xml version="1.0"?><root a="1"><child>text</child></root>`),
		protocolExchange("application/json", `{"query":"query { users { id name } }","variables":{},"operationName":null}`),
		protocolExchange("application/json", `{"a":"x","b":"user@example.invalid","c":42}`),
		protocolExchange("text/plain", "alpha beta"),
	}
	for _, ex := range fixtures {
		assertReproducible(t, p, ex)
	}
}

func TestPipelineSingleByteHeaderBudgetPreservesRejectedInput(t *testing.T) {
	cfg := model.MutationConfig{Headers: true, MaxHdrLen: 1, Header: []string{"long_value"}}
	p := NewPipeline(cfg, PipelineResources{})
	ex := protocolExchange("text/plain", "x")
	for i := int64(0); i < 20; i++ {
		got := p.Mutate(ex, rand.New(rand.NewSource(i)), 1)
		if got.Status != MutationSkipped || len(got.Operators) != 0 || !reflect.DeepEqual(got.Exchange, ex) {
			t.Fatal("over-budget input must be preserved and skipped, not truncated into a different request")
		}
	}
}

func TestPipelineConcurrentImmutableSeed(t *testing.T) {
	p := NewPipeline(DefaultConfig(), PipelineResources{})
	ex := protocolExchange("application/json", `{"email":"a@example.invalid","nested":{"a":"x","b":"y"}}`)
	original := cloneExchange(ex)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for n := 0; n < 50; n++ {
				_ = p.Mutate(ex, rand.New(rand.NewSource(int64(worker*50+n))), .7)
			}
		}(worker)
	}
	wg.Wait()
	if !reflect.DeepEqual(ex, original) {
		t.Fatal("shared input was modified")
	}
}
