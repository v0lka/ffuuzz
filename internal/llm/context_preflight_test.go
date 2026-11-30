package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
)

func contextPreflightProps() map[string]any {
	return map[string]any{"build_info": "b11669-620d2225c", "model_alias": "fixture-primary", "model_path": "synthetic/model.gguf", "is_sleeping": false,
		"default_generation_settings": map[string]any{"n_ctx": 8192}, "total_slots": 1,
		"modalities":    map[string]any{"vision": false, "audio": false, "video": false},
		"chat_template": "synthetic template", "chat_template_tool_use": "synthetic tool template", "bos_token": "<bos>", "eos_token": "<eos>"}
}

func contextPreflightModels() map[string]any {
	return map[string]any{"object": "list", "data": []any{map[string]any{"id": "fixture-primary", "aliases": []any{"fixture-local"}, "owned_by": "llamacpp", "meta": map[string]any{"n_ctx": 8192, "size": 123456}}}}
}

func contextPreflightFixture(t *testing.T, handler http.HandlerFunc, options AgentOptions) *AgentCaller {
	t.Helper()
	return contextPreflightTimeoutFixture(t, handler, options, time.Second)
}

func contextPreflightTimeoutFixture(t *testing.T, handler http.HandlerFunc, options AgentOptions, timeout time.Duration) *AgentCaller {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	if options.ContextTokens == 0 {
		options.ContextTokens = 8192
	}
	caller, err := NewAgentCaller(config.LLMConfig{Enabled: true, Model: "fixture-local", BaseURL: server.URL + "/prefix/v1", APIKey: "fixture-key", ContextPreflight: "llama_cpp", MaxTokens: 256, Timeout: timeout}, options)
	if err != nil {
		t.Fatal(err)
	}
	return caller
}

func contextPreflightMetadata(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	switch r.URL.Path {
	case "/prefix/props":
		writeAgentEnvelope(t, w, contextPreflightProps())
	case "/prefix/v1/models":
		writeAgentEnvelope(t, w, contextPreflightModels())
	default:
		return false
	}
	if r.Method != http.MethodGet {
		t.Error("metadata request was not read-only")
	}
	return true
}

func TestAgentExactContextCountsFinalWireAndPrivateContinuation(t *testing.T) {
	t.Setenv("OPENAI_ORG_ID", "foreign-org")
	t.Setenv("OPENAI_PROJECT_ID", "foreign-project")
	var counts, chats, admissions, requests atomic.Int32
	var counted []byte
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("OpenAI-Organization") != "" || r.Header.Get("OpenAI-Project") != "" {
			t.Error("preflight or generation lost configured credential isolation")
		}
		if contextPreflightMetadata(t, w, r) {
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/prefix/v1/chat/completions/input_tokens":
			counted = bytes.Clone(data)
			index := counts.Add(1)
			var wire map[string]any
			if json.Unmarshal(data, &wire) != nil || wire["tool_choice"] != "required" || wire["parallel_tool_calls"] != false || wire["stream"] != false || wire["max_tokens"] != float64(128) || len(wire["tools"].([]any)) != 2 {
				t.Error("counter received an incomplete or different SDK request")
			}
			if index == 2 && !bytes.Contains(data, []byte(privateContextCanary)) {
				t.Error("counter omitted genuine private continuation")
			}
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700 + index})
		case "/prefix/v1/chat/completions":
			if !bytes.Equal(data, counted) || counts.Load() != admissions.Load() {
				t.Error("generation differs from counted wire or preceded admission")
			}
			if chats.Add(1) == 1 {
				writeAgentEnvelope(t, w, privateContextEnvelope("exact-private", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning_content": privateContextCanary + "EXACT"}))
			} else {
				writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
			}
		default:
			t.Error("unexpected preflight endpoint")
			http.NotFound(w, r)
		}
	}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, req AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		index := admissions.Add(1)
		if counts.Load() != index || req.InputTokens != 700+int(index) || req.OutputTokens != 128 || req.ModelIdentity != "openai/fixture-local" {
			t.Error("admission did not reserve the exact final prompt", req)
		}
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	if requests.Load() != 0 {
		t.Fatal("constructor performed network I/O")
	}
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	privateContextPublic(t, response)
	response, err = caller.Call(context.Background(), privateContextContinuation(request, response, "bounded selected input"))
	if err != nil || counts.Load() != 2 || chats.Load() != 2 || admissions.Load() != 2 {
		t.Fatal("exact private continuation failed", err)
	}
	privateContextPublic(t, response)
}

func TestAgentExactContextFitReservesOutputBeforeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		limit int
		fit   bool
	}{
		{"fits_at_guard", 7244, 8192, true},
		{"output_exceeds_guard", 7245, 8192, false},
		{"qwen_observed_prompt", 8551, 8192, false},
		{"lowered_host_cap", 4000, 4096, false},
		{"exact_replaces_overestimate", 700, 8192, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var counts, admissions, chats atomic.Int32
			var observed AgentCallUsage
			caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if contextPreflightMetadata(t, w, r) {
					return
				}
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					counts.Add(1)
					writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": tc.count})
					return
				}
				chats.Add(1)
				writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
			}, AgentOptions{ContextTokens: tc.limit, UsageObserver: func(u AgentCallUsage) { observed = u }, Admit: func(ctx context.Context, req AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admissions.Add(1)
				if req.InputTokens != tc.count {
					t.Error("estimated input admitted")
				}
				return ctx, func(AgentCallUsage) error { return nil }, nil
			}})
			request := agentRequest()
			if tc.name == "exact_replaces_overestimate" {
				request.Messages[0].Content = strings.Repeat("wide estimate ", 4000)
			}
			response, err := caller.Call(context.Background(), request)
			if counts.Load() != 1 {
				t.Fatal("exact profile skipped counting or retried")
			}
			if tc.fit {
				if err != nil || response == nil || admissions.Load() != 1 || chats.Load() != 1 {
					t.Fatal("fitting exact request rejected", err)
				}
			} else if !errors.Is(err, ErrContextLimit) || response != nil || admissions.Load() != 0 || chats.Load() != 0 || observed.Attempted || observed.InputTokens != 0 {
				t.Fatal("oversized final prompt reached admission/inference or lost failure identity", err, observed)
			}
		})
	}
}

func TestAgentExactContextCapabilityFailuresStayClosed(t *testing.T) {
	for _, mode := range []string{"missing_count", "wrong_count_shape", "duplicate_count", "negative_count", "fraction_count", "overflow_count", "oversized_count", "wrong_build", "wrong_model", "wrong_context", "multiple_models", "template_changed", "model_changed", "sleeping", "multimodal", "metadata_too_large", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var chats, admissions, propsCalls, modelCalls, redirects atomic.Int32
			redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { redirects.Add(1) }))
			defer redirect.Close()
			caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/prefix/props":
					index := propsCalls.Add(1)
					props := contextPreflightProps()
					switch mode {
					case "wrong_build":
						props["build_info"] = "b11669-000000000"
					case "wrong_context":
						props["default_generation_settings"] = map[string]any{"n_ctx": 16384}
					case "sleeping":
						props["is_sleeping"] = true
					case "multimodal":
						props["modalities"] = map[string]any{"vision": true, "audio": false, "video": false}
					case "template_changed":
						if index == 2 {
							props["chat_template"] = "changed template"
						}
					case "metadata_too_large":
						props["chat_template"] = strings.Repeat("m", maxContextMetadataBytes+1)
					}
					writeAgentEnvelope(t, w, props)
				case "/prefix/v1/models":
					index := modelCalls.Add(1)
					models := contextPreflightModels()
					model := models["data"].([]any)[0].(map[string]any)
					if mode == "wrong_model" {
						model["aliases"] = []any{"unselected-model"}
					}
					if mode == "multiple_models" {
						models["data"] = append(models["data"].([]any), model)
					}
					if mode == "model_changed" && index == 2 {
						model["meta"].(map[string]any)["size"] = 123457
					}
					writeAgentEnvelope(t, w, models)
				case "/prefix/v1/chat/completions/input_tokens":
					switch mode {
					case "missing_count":
						http.NotFound(w, r)
					case "wrong_count_shape":
						_, _ = io.WriteString(w, `{"input_tokens":700}`)
					case "duplicate_count":
						_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":700,"input_tokens":1}`)
					case "negative_count":
						_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":-1}`)
					case "fraction_count":
						_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":1.5}`)
					case "overflow_count":
						_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":9999999999999999999999}`)
					case "oversized_count":
						_, _ = io.WriteString(w, strings.Repeat(" ", 2049))
					case "redirect":
						http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
					default:
						writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
					}
				default:
					chats.Add(1)
					writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
				}
			}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admissions.Add(1)
				return ctx, func(AgentCallUsage) error { return nil }, nil
			}})
			response, err := caller.Call(context.Background(), agentRequest())
			var failure interface{ ModelFailureCode() string }
			if err == nil || response != nil || chats.Load() != 0 || admissions.Load() != 0 || redirects.Load() != 0 || strings.Contains(err.Error(), "synthetic/model") || strings.Contains(err.Error(), "fixture-key") {
				t.Fatal("failed capability fell back, dispatched or leaked data", err)
			}
			if !errors.As(err, &failure) || failure.ModelFailureCode() != "MODEL_UNAVAILABLE" {
				t.Fatal("capability failure lost its safe unavailable category", err)
			}
		})
	}
}

func TestAgentExactContextAdmissionErrorAndCancellationRemainUnsent(t *testing.T) {
	for _, mode := range []string{"host_error", "host_cancel", "count_cancel", "settlement_error"} {
		t.Run(mode, func(t *testing.T) {
			var chats, admissions, settlements atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failure := errors.New("synthetic host admission identity")
			var settled AgentCallUsage
			caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if contextPreflightMetadata(t, w, r) {
					return
				}
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					if mode == "count_cancel" {
						cancel()
						return
					}
					writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
					return
				}
				chats.Add(1)
				writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
			}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admissions.Add(1)
				if mode == "host_error" {
					return nil, nil, failure
				}
				if mode == "host_cancel" {
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				return ctx, func(u AgentCallUsage) error {
					settlements.Add(1)
					settled = u
					if mode == "settlement_error" {
						return failure
					}
					return nil
				}, nil
			}})
			response, err := caller.Call(ctx, agentRequest())
			if response != nil {
				t.Fatal("failed call published response")
			}
			switch mode {
			case "host_error":
				if !errors.Is(err, failure) || chats.Load() != 0 || settlements.Load() != 0 {
					t.Fatal("host failure identity lost or effect sent", err)
				}
			case "host_cancel":
				if !errors.Is(err, context.Canceled) || chats.Load() != 0 || settlements.Load() != 1 || settled.Attempted || settled.InputTokens != 0 || settled.OutputTokens != 0 {
					t.Fatal("cancelled admitted call was not proven unsent", err, settled)
				}
			case "count_cancel":
				if !errors.Is(err, context.Canceled) || chats.Load() != 0 || admissions.Load() != 0 {
					t.Fatal("cancelled count reached admission or generation", err)
				}
			case "settlement_error":
				if !errors.Is(err, failure) || chats.Load() != 1 || settlements.Load() != 1 || !settled.Attempted {
					t.Fatal("settlement failure lost or retried", err)
				}
			}
		})
	}
}

func TestAgentExactContextMissingUsageKeepsExactInputAndOutputReservation(t *testing.T) {
	var observed AgentCallUsage
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		envelope := agentEnvelope("finish", `{"answer":"ready"}`)
		delete(envelope, "usage")
		writeAgentEnvelope(t, w, envelope)
	}, AgentOptions{UsageObserver: func(u AgentCallUsage) { observed = u }})
	response, err := caller.Call(context.Background(), agentRequest())
	if err != nil || response == nil || !observed.Estimated || !observed.Attempted || observed.InputTokens != 700 || observed.OutputTokens != 128 {
		t.Fatal("missing usage discarded exact input or output reserve", err, observed)
	}
}

func TestAgentExactContextProviderFailuresRemainBoundedAndUnsent(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{400, "MODEL_UNAVAILABLE"}, {401, "MODEL_AUTH_FAILED"}, {429, "MODEL_RATE_LIMITED"}, {500, "MODEL_UNAVAILABLE"}} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var counts, chats atomic.Int32
			caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if contextPreflightMetadata(t, w, r) {
					return
				}
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					counts.Add(1)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, "PROVIDER_PRIVATE_FAILURE_TEXT")
					return
				}
				chats.Add(1)
			}, AgentOptions{})
			_, err := caller.Call(context.Background(), agentRequest())
			var failure interface{ ModelFailureCode() string }
			if !errors.As(err, &failure) || failure.ModelFailureCode() != tc.code || strings.Contains(err.Error(), "PRIVATE") || counts.Load() != 1 || chats.Load() != 0 {
				t.Fatal("preflight failure lost category, leaked or dispatched", err)
			}
		})
	}
}

func TestAgentExactContextRejectionClearsOwnedPrivateContinuation(t *testing.T) {
	var counts, chats, admissions atomic.Int32
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		data, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			index := counts.Add(1)
			if index == 2 && !bytes.Contains(data, []byte(privateContextCanary)) || index == 3 && bytes.Contains(data, []byte(privateContextCanary)) {
				t.Error("rejected exact continuation lost ownership or contaminated a fresh interaction")
			}
			count := 700
			if index == 2 {
				count = 8551
			}
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": count})
			return
		}
		if chats.Add(1) == 1 {
			writeAgentEnvelope(t, w, privateContextEnvelope("exact-owned", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "OWNED"}))
		} else {
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"fresh"}`))
		}
	}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admissions.Add(1)
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := caller.Call(context.Background(), privateContextContinuation(request, response, "bounded page")); !errors.Is(err, ErrContextLimit) || response != nil {
		t.Fatal("oversized private continuation dispatched", err)
	}
	response, err = caller.Call(context.Background(), privateContextRequest())
	if err != nil || response == nil || counts.Load() != 3 || admissions.Load() != 2 || chats.Load() != 2 {
		t.Fatal("context rejection did not clear its owned private chain", err)
	}
	privateContextPublic(t, response)
}

func TestAgentExactContextAdmissionQueueExcludesProviderTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	queued, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	taskDeadline, _ := ctx.Deadline()
	var counts, chats atomic.Int32
	caller := contextPreflightTimeoutFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			counts.Add(1)
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		chats.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
	}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(taskDeadline) {
			t.Error("provider timeout shortened the host queue context")
		}
		close(queued)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-release:
			return ctx, func(AgentCallUsage) error { return nil }, nil
		}
	}}, timeout)
	done := make(chan error, 1)
	go func() {
		_, err := caller.Call(ctx, agentRequest())
		done <- err
	}()
	select {
	case <-queued:
	case err := <-done:
		t.Fatal("call failed before admission queue", err)
	}
	// Hold admission through both possible provider timers, then explicitly
	// release it. No scheduling assumption decides whether generation begins.
	timer := time.NewTimer(2 * timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		t.Fatal("provider timer expired while waiting for host admission", err)
	case <-timer.C:
	}
	if chats.Load() != 0 {
		t.Fatal("generation bypassed host queue")
	}
	close(release)
	if err := <-done; err != nil || counts.Load() != 1 || chats.Load() != 1 {
		t.Fatal("queued call did not receive a fresh generation timeout", err)
	}
}

func TestAgentExactContextTaskStopCancelsAdmissionQueue(t *testing.T) {
	queued := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := errors.New("synthetic task Stop")
	var chats, settlements atomic.Int32
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		chats.Add(1)
	}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		close(queued)
		<-ctx.Done()
		return nil, nil, stop
	}, UsageObserver: func(usage AgentCallUsage) {
		if usage.Attempted || usage.InputTokens != 0 || usage.OutputTokens != 0 {
			t.Error("stopped queue consumed a model reservation")
		}
		settlements.Add(1)
	}})
	done := make(chan error, 1)
	go func() {
		_, err := caller.Call(ctx, agentRequest())
		done <- err
	}()
	select {
	case <-queued:
	case err := <-done:
		t.Fatal("call failed before task queue", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, stop) || chats.Load() != 0 || settlements.Load() != 1 {
		t.Fatal("task Stop lost identity or reached generation", err)
	}
}

func TestAgentExactContextCountAndGenerationHaveSeparateTimeouts(t *testing.T) {
	for _, stage := range []string{"count", "generation"} {
		t.Run(stage, func(t *testing.T) {
			var counts, chats, admissions atomic.Int32
			var observed AgentCallUsage
			caller := contextPreflightTimeoutFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if contextPreflightMetadata(t, w, r) {
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					counts.Add(1)
					if stage == "generation" {
						writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
						return
					}
				} else {
					chats.Add(1)
				}
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("provider stage did not receive cancellation")
				}
			}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admissions.Add(1)
				return ctx, func(AgentCallUsage) error { return nil }, nil
			}, UsageObserver: func(usage AgentCallUsage) { observed = usage }}, 100*time.Millisecond)
			_, err := caller.Call(context.Background(), agentRequest())
			if !errors.Is(err, context.DeadlineExceeded) || counts.Load() != 1 {
				t.Fatal("provider stage lost its bounded deadline or repeated counting", err)
			}
			if stage == "count" {
				if admissions.Load() != 0 || chats.Load() != 0 || observed.Attempted {
					t.Fatal("count timeout admitted or dispatched inference")
				}
			} else if admissions.Load() != 1 || chats.Load() != 1 || !observed.Attempted || observed.InputTokens != 700 || observed.OutputTokens != 128 {
				t.Fatal("generation timeout lost attempted consumption", observed)
			}
		})
	}
}

func TestAgentExactContextPostAdmissionBindingDriftSettlesUnsent(t *testing.T) {
	var admitted atomic.Bool
	var counts, chats, settlements atomic.Int32
	var settled AgentCallUsage
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/prefix/props" {
			props := contextPreflightProps()
			if admitted.Load() {
				props["chat_template"] = "changed while queued"
			}
			writeAgentEnvelope(t, w, props)
			return
		}
		if contextPreflightMetadata(t, w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			counts.Add(1)
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		chats.Add(1)
	}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admitted.Store(true)
		return ctx, func(usage AgentCallUsage) error {
			settlements.Add(1)
			settled = usage
			return nil
		}, nil
	}})
	_, err := caller.Call(context.Background(), agentRequest())
	var failure interface{ ModelFailureCode() string }
	if !errors.As(err, &failure) || failure.ModelFailureCode() != "MODEL_UNAVAILABLE" || counts.Load() != 1 || chats.Load() != 0 || settlements.Load() != 1 || settled.Attempted || settled.InputTokens != 0 || settled.OutputTokens != 0 {
		t.Fatal("post-queue drift reused count or spent its reservation", err, settled)
	}
}

type contextPreflightCancelTransport struct {
	base   http.RoundTripper
	cancel context.CancelFunc
	models atomic.Int32
}

func (t *contextPreflightCancelTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err == nil && strings.HasSuffix(request.URL.Path, "/models") && t.models.Add(1) == 3 {
		response.Body = contextPreflightCancelBody{ReadCloser: response.Body, cancel: t.cancel}
	}
	return response, err
}

type contextPreflightCancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b contextPreflightCancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func TestAgentExactContextCancellationAtFinalFenceSettlesUnsent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var chats, settlements atomic.Int32
	var settled AgentCallUsage
	caller := contextPreflightFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		chats.Add(1)
	}, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		return ctx, func(usage AgentCallUsage) error {
			settlements.Add(1)
			settled = usage
			return nil
		}, nil
	}})
	transport := &contextPreflightCancelTransport{base: caller.preflight.base, cancel: cancel}
	caller.preflight.base = transport
	_, err := caller.Call(ctx, agentRequest())
	if !errors.Is(err, context.Canceled) || transport.models.Load() != 3 || chats.Load() != 0 || settlements.Load() != 1 || settled.Attempted || settled.InputTokens != 0 || settled.OutputTokens != 0 {
		t.Fatal("known cancellation at final metadata fence spent its reservation", err, settled)
	}
}

// The server count is independent of SDK-side JSON serialization choices. An
// arbitrary template kwarg already on the final body must be counted unchanged.
func TestAgentExactContextCountsWireTemplateKwargs(t *testing.T) {
	var countBody, chatBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contextPreflightMetadata(t, w, r) {
			return
		}
		data, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			countBody = data
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
			return
		}
		chatBody = data
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
	}))
	defer server.Close()
	base := providerHTTPClient(time.Second).Transport
	preflight := newAgentContextPreflight(config.LLMConfig{Model: "fixture-local", BaseURL: server.URL + "/prefix/v1", ContextTokens: 8192}, base)
	state := &sdkAgentCallState{tools: map[string]agentToolSchema{}}
	state.prepareDispatch = func(wire *http.Request, data []byte) (context.Context, error) {
		_, err := preflight.count(wire, data)
		return wire.Context(), err
	}
	schema, wire, err := compileAgentSchema(json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`))
	if err != nil {
		t.Fatal(err)
	}
	state.tools["finish"] = agentToolSchema{schema: schema, wire: wire}
	ctx := context.WithValue(context.Background(), sdkCallPolicyKey{}, sdkCallPolicy{agent: state})
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/prefix/v1/chat/completions", strings.NewReader(`{"model":"fixture-local","messages":[{"role":"user","content":"synthetic"}],"max_completion_tokens":128,"tools":[{"type":"function","function":{"name":"finish","parameters":`+string(wire)+`}}],"chat_template_kwargs":{"enable_thinking":false,"reasoning_effort":"low"}}`))
	transport := sdkContractTransport{base: base, endpoint: request.URL.String()}
	response, err := transport.exchange(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if err != nil || !bytes.Equal(countBody, chatBody) || !bytes.Contains(countBody, []byte(`"enable_thinking":false`)) {
		t.Fatal("wire kwargs drifted between count and inference", err)
	}
}
