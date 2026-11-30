package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/mutate"
)

func payloadRequest() mutate.LLMPayloadRequest {
	return mutate.LLMPayloadRequest{Version: mutate.LLMPromptVersion, MaxPayloads: 2, Targets: []mutate.LLMPayloadTarget{{ID: "t1", Semantic: "email", LengthBucket: "short"}}}
}

func TestPayloadProviderProtocolsAndStrictOutput(t *testing.T) {
	for _, kind := range []string{"openai"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				encoded, _ := json.Marshal(request)
				if !strings.Contains(string(encoded), mutate.LLMPromptVersion) || strings.Contains(string(encoded), "root_cause") {
					t.Error("wrong workflow schema", string(encoded))
				}
				_ = json.NewEncoder(w).Encode(providerEnvelope(kind, `{"payloads":[{"target_id":"t1","value":"test@example.invalid"}]}`, stopReason(kind)))
			}, time.Second)
			generator, ok := p.(mutate.PayloadGenerator)
			if !ok {
				t.Fatal("provider does not implement payload interface")
			}
			batch, err := generator.GeneratePayloads(context.Background(), payloadRequest())
			if err != nil || batch.Model != kind+"/fixture-model" || len(batch.Payloads) != 1 || calls != 1 {
				t.Fatal(batch, err, calls)
			}
		})
	}
}

func TestPayloadParserRejectsMalformedPlans(t *testing.T) {
	for _, content := range []string{
		`{"payloads":[]}`, `{"payloads":null}`, `{"payloads":[{"target_id":"t1","value":null}]}`,
		`{"payloads":[{"target_id":"other","value":"x"}]}`,
		`{"payloads":[{"target_id":"t1","value":"x","url":"http://bad.invalid"}]}`,
		`{"payloads":[{"target_id":"t1","value":"x","value":"y"}]}`,
		`{"payloads":[{"target_id":"t1","value":"x"},{"target_id":"t1","value":"x"}]}`,
		`{"payloads":[{"target_id":"t1","value":"x"}],"payloads":[]}`,
		`{"Payloads":[{"target_id":"t1","value":"x"}]}`,
		`{"payloads":[{"target_id":"t1","value":"x"}]} trailing`,
		"```json\n{\"payloads\":[]}\n```", strings.Repeat(" ", mutate.MaxLLMResponseBytes+1),
	} {
		if _, err := parsePayloads(content, payloadRequest()); err == nil {
			t.Fatalf("invalid content accepted: %q", content)
		}
	}
}

func FuzzPayloadParser(f *testing.F) {
	f.Add(`{"payloads":[{"target_id":"t1","value":"x"}]}`)
	f.Fuzz(func(t *testing.T, content string) {
		values, err := parsePayloads(content, payloadRequest())
		if err == nil && mutate.ValidateLLMPayloads(payloadRequest(), values) != nil {
			t.Fatal("parser accepted invalid payloads")
		}
	})
}
