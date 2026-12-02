package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestTextWorkflowsRejectContextBeforeReadinessOrDispatch(t *testing.T) {
	var calls, prepares atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	workflows := map[string]func(triage.LLMProvider) error{
		"analysis": func(p triage.LLMProvider) error {
			_, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
			return err
		},
		"report": func(p triage.LLMProvider) error {
			_, err := p.GenerateReport(context.Background(), []triage.LLMReportInput{{ID: "f1"}})
			return err
		},
		"payloads": func(p triage.LLMProvider) error {
			_, err := p.(mutate.PayloadGenerator).GeneratePayloads(context.Background(), payloadRequest())
			return err
		},
	}
	for name, run := range workflows {
		t.Run(name, func(t *testing.T) {
			p, err := newProvider(config.LLMConfig{Enabled: true, Model: "fixture", BaseURL: server.URL + "/v1", MaxTokens: 512, ContextTokens: 513}, zerolog.Nop(), func(context.Context) error {
				prepares.Add(1)
				return nil
			}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var failure *model.LLMError
			if err := run(p); !errors.As(err, &failure) || failure.Code != "LLM_INPUT_TOO_LARGE" || failure.ModelFailureCode() != "MODEL_CONTEXT_LIMIT" {
				t.Fatalf("lost local context failure: %v", err)
			}
			if prepares.Load() != 0 || calls.Load() != 0 {
				t.Fatal("context rejection loaded or called a model", prepares.Load(), calls.Load())
			}
		})
	}
}

func TestTextContextCountsSystemInputAndFullOutputAtBoundary(t *testing.T) {
	request := chatRequest{system: strings.Repeat("system ", 120), prompt: "small user input", maxTokens: 128}
	messages := []spark.Message{{Role: "system", Content: request.system}, {Role: "user", Content: request.prompt}}
	needed := spark.NewSimpleTokenCounter().CountMessages(messages) + request.maxTokens
	// This is the smallest context whose 90% allowance holds this request.
	boundary := (needed*10 + 8) / 9
	for _, limit := range []int{boundary - 1, boundary} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				var wire struct {
					Messages  []spark.Message `json:"messages"`
					MaxTokens int             `json:"max_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Error(err)
				}
				if spark.NewSimpleTokenCounter().CountMessages(wire.Messages)+wire.MaxTokens > limit*9/10 || wire.MaxTokens != request.maxTokens {
					t.Error("wire request exceeded context or shortened the answer allowance")
				}
				_ = json.NewEncoder(w).Encode(providerEnvelope("openai", "complete", "stop"))
			}))
			defer server.Close()
			p, err := NewProvider(config.LLMConfig{Enabled: true, Model: "fixture", BaseURL: server.URL + "/v1", MaxTokens: request.maxTokens, ContextTokens: limit}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			answer, err := p.(*provider).generate(context.Background(), request)
			if limit == boundary {
				if err != nil || answer != "complete" || calls.Load() != 1 {
					t.Fatal("request at the context boundary was rejected", answer, err, calls.Load())
				}
			} else {
				var failure *model.LLMError
				if !errors.As(err, &failure) || failure.Code != "LLM_INPUT_TOO_LARGE" || calls.Load() != 0 {
					t.Fatal("oversized request reached inference", err, calls.Load())
				}
			}
		})
	}
}

func TestTextContextCountsOnlyTheSelectedResponseFormat(t *testing.T) {
	for name, request := range map[string]chatRequest{
		"analysis": {system: "system", prompt: "input", maxTokens: 128, analysis: true},
		"report":   {system: "system", prompt: "input", maxTokens: 128, outputSchema: json.RawMessage(reportPlanSchema)},
		"payloads": {system: "system", prompt: "input", maxTokens: 128, outputSchema: payloadJSONSchema},
	} {
		for _, format := range []string{"text", "json_object", "json_schema"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(providerEnvelope("openai", "complete", "stop"))
				}))
				defer server.Close()
				p, err := NewProvider(config.LLMConfig{Enabled: true, Model: "fixture", BaseURL: server.URL + "/v1", MaxTokens: 128, ContextTokens: 256, ResponseFormat: format}, zerolog.Nop())
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.(*provider).generate(context.Background(), request)
				if format == "json_schema" {
					var failure *model.LLMError
					if !errors.As(err, &failure) || failure.Code != "LLM_INPUT_TOO_LARGE" || calls.Load() != 0 {
						t.Fatal("structured schema was omitted from context", err, calls.Load())
					}
				} else if err != nil || calls.Load() != 1 {
					t.Fatal("unsent schema consumed context in prompt-only/JSON mode", err, calls.Load())
				}
			})
		}
	}
}

func TestTextContextKeepsCancellationAndFrozenProfileLimits(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(providerEnvelope("openai", validAnalysis, "stop"))
	}))
	defer server.Close()
	base := config.LLMConfig{Enabled: true, Model: "same-model", BaseURL: server.URL + "/v1", MaxTokens: 512, ContextTokens: 8192}
	narrow := base
	narrow.ContextTokens = 513
	registry, err := NewRegistry(base, []config.LLMBackendConfig{{ID: "narrow", Config: narrow}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"narrow", "default", "narrow"} {
		p, err := registry.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
		if id == "default" && err != nil || id == "narrow" && err == nil {
			t.Fatal("profile context was raised or shared", id, err)
		}
	}
	p, _ := registry.Get("narrow")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.AnalyzeFinding(ctx, triage.LLMAnalysisRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatal("context rejection hid cancellation", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := p.AnalyzeFinding(ctx, triage.LLMAnalysisRequest{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("context rejection hid deadline", err)
	}
	if calls.Load() != 1 {
		t.Fatal("rejected or canceled requests reached the model", calls.Load())
	}
}
