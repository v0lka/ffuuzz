package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Legacy JSON mode and explicit schema mode must use the same strict parser.
func TestOpenAIStructuredOutputDialect(t *testing.T) {
	for _, format := range []string{"", "json_object", "json_schema", "text"} {
		t.Run("format_"+format, func(t *testing.T) {
			var request map[string]json.RawMessage
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(providerEnvelope("openai", validAnalysis, "stop"))
			}))
			defer server.Close()
			p, err := NewProvider(config.LLMConfig{Enabled: true, Provider: "openai", Model: "fixture",
				APIKey: "fixture", BaseURL: server.URL + "/v1", ResponseFormat: format, Timeout: time.Second}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{Method: "GET"}); err != nil {
				t.Fatal(err)
			}
			var output struct {
				Type   string `json:"type"`
				Schema *struct {
					Strict bool            `json:"strict"`
					Value  json.RawMessage `json:"schema"`
				} `json:"json_schema"`
			}
			if err := json.Unmarshal(request["response_format"], &output); err != nil {
				t.Fatal(err)
			}
			if format == "text" || format == "" {
				if output.Type != "text" || output.Schema != nil {
					t.Fatal("prompt-only mode did not explicitly clear server grammar")
				}
			} else if format == "json_schema" {
				if output.Type != "json_schema" || output.Schema == nil || !output.Schema.Strict || string(output.Schema.Value) != analysisSchema {
					t.Fatal("explicit schema dialect lost strict analysis contract")
				}
			} else if output.Type != "json_object" || output.Schema != nil {
				t.Fatal("legacy OpenAI-compatible endpoint changed its wire format")
			}
		})
	}
}

// A workflow schema applies only to that call; text requests remain ordinary text.
func TestStructuredWorkflowSchemaIsolation(t *testing.T) {
	for _, kind := range []string{"openai"} {
		t.Run(kind, func(t *testing.T) {
			var request map[string]json.RawMessage
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(providerEnvelope(kind, `{"values":[]}`, "stop"))
			}))
			defer server.Close()
			p, err := NewProvider(config.LLMConfig{Enabled: true, Provider: kind, Model: "fixture", APIKey: "fixture",
				BaseURL: server.URL, ResponseFormat: "json_schema", Timeout: time.Second}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			schema := json.RawMessage(`{"type":"object","additionalProperties":false,"required":["values"],"properties":{"values":{"type":"array","items":{"type":"string"}}}}`)
			if _, err := p.(*provider).generate(context.Background(), chatRequest{system: "Synthetic fixture", prompt: "{}", maxTokens: 128, outputSchema: schema}); err != nil {
				t.Fatal(err)
			}
			got := request["format"]
			if kind == "openai" {
				var output struct {
					Schema struct {
						Value json.RawMessage `json:"schema"`
					} `json:"json_schema"`
				}
				if err := json.Unmarshal(request["response_format"], &output); err != nil {
					t.Fatal(err)
				}
				got = output.Schema.Value
			}
			if string(got) != string(schema) {
				t.Fatal("prepared workflow did not receive its own bounded schema")
			}
			request = nil
			if _, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{Classification: "Unconfirmed Indicator"}); err != nil {
				t.Fatal(err)
			}
			if len(request["response_format"]) != 0 || len(request["format"]) != 0 {
				t.Fatal("structured settings leaked into a later text workflow")
			}
		})
	}
}
