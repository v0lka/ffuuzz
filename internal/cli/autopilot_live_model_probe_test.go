package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
)

type autopilotLiveModelProbe struct {
	BaseURL, Model, PreflightMode                           string
	ContextTokens                                           int
	calls, scriptedCalls, countRequests, matchedGenerations atomic.Int64
	inputTokens, outputTokens                               atomic.Int64
	reporterOnly                                            bool
	forbiddenMu                                             sync.RWMutex
	forbidden                                               []string
}

func autopilotNewLiveModelProbe(t *testing.T, reporterOnly bool) *autopilotLiveModelProbe {
	t.Helper()
	endpoint, name := os.Getenv("FFUUZZ_LIVE_LLM_BASE_URL"), os.Getenv("FFUUZZ_LIVE_LLM_MODEL")
	contextTokens, err := strconv.Atoi(os.Getenv("FFUUZZ_LIVE_LLM_CONTEXT_TOKENS"))
	if endpoint == "" || name == "" || err != nil || contextTokens <= 2048 || contextTokens > 32768 {
		t.Fatal("explicit local endpoint/model and configured context above2048/at most32768 required")
	}
	if _, err := (config.LLMConfig{Enabled: true, BaseURL: endpoint, Model: name, MaxTokens: 2048, ContextTokens: contextTokens}).Resolve(); err != nil {
		t.Fatal("live model endpoint must satisfy local connection policy", err)
	}
	out := &autopilotLiveModelProbe{Model: name, ContextTokens: contextTokens, PreflightMode: os.Getenv("FFUUZZ_LIVE_LLM_CONTEXT_PREFLIGHT"), reporterOnly: reporterOnly, forbidden: []string{"claim_id", "request_key"}}
	// Preserve real model bytes while logging only bounded schema metadata and
	// host failure codes. Failures remain diagnosable
	// without retaining conversation text, authorization headers or HTTP inputs.
	calls, scriptedCalls := &out.calls, &out.scriptedCalls
	preflightMode := out.PreflightMode
	var countedBodies sync.Map
	countRequests, matchedGenerations := &out.countRequests, &out.matchedGenerations
	transport := &http.Transport{Proxy: nil}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 95 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(body) > 1<<20 {
			t.Error("invalid live model request size")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out.forbiddenMu.RLock()
		private := false
		for _, value := range out.forbidden {
			private = private || strings.Contains(string(body), value)
		}
		out.forbiddenMu.RUnlock()
		if private {
			t.Error("private execution authority reached live model request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if preflightMode == "llama_cpp" {
			// Observe exact preflight without rewriting any model request. The
			// application profile points at this same-origin diagnostic proxy.
			base := strings.TrimRight(endpoint, "/")
			preflightURL := ""
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/props":
				preflightURL = strings.TrimSuffix(base, "/v1") + "/props"
			case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
				preflightURL = base + "/models"
			case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions/input_tokens":
				preflightURL = base + "/chat/completions/input_tokens"
			}
			if preflightURL != "" && r.URL.RawQuery == "" {
				request, requestErr := http.NewRequestWithContext(r.Context(), r.Method, preflightURL, bytes.NewReader(body))
				if requestErr != nil {
					t.Error("invalid live preflight forwarding request")
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", r.Header.Get("Authorization"))
				response, responseErr := client.Do(request)
				if responseErr != nil {
					t.Error("live preflight endpoint unavailable")
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				defer func() { _ = response.Body.Close() }()
				raw, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
				if readErr != nil || len(raw) > 1<<20 {
					t.Error("invalid live preflight response size")
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				if r.Method == http.MethodPost && response.StatusCode == http.StatusOK {
					countRequests.Add(1)
					countedBodies.Store(sha256.Sum256(body), true)
				}
				w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
				w.WriteHeader(response.StatusCode)
				_, _ = w.Write(raw)
				return
			}
			if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.URL.RawQuery != "" {
				t.Error("unexpected live exact-preflight endpoint")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, counted := countedBodies.LoadAndDelete(sha256.Sum256(body)); !counted {
				t.Error("generation bytes did not match a successful exact token count")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			matchedGenerations.Add(1)
		}
		phase, err := autopilotProductCheckPlannerRequest(body)
		if err != nil {
			t.Error("real Planner did not receive the phase-bound tool set:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if phase != nil {
			t.Logf("Planner request (scripted=%t): phase=%s start_approved=%t execution_allowed=%t", reporterOnly, phase.Phase, phase.StartApproved, phase.ExecutionAllowed)
		}
		if reporterOnly {
			diagnostic, diagnosticErr := autopilotLiveReporterDiagnostic(body, []byte(`{}`))
			if diagnosticErr != nil {
				t.Error("cannot identify isolated Reporter request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if diagnostic == nil {
				tool, args, decisionErr := autopilotProductMetadataDecision(body)
				if decisionErr != nil {
					t.Error("controlled Planner/Recon decision failed:", decisionErr)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				encoded, _ := json.Marshal(args)
				call := scriptedCalls.Add(1)
				out.inputTokens.Add(100)
				out.outputTokens.Add(30)
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"model": name, "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("controlled-%d", call), "type": "function", "function": map[string]any{"name": tool, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
					t.Error(err)
				}
				return
			}
		}
		// Inspect only synthetic metadata above; forward the original request
		// bytes unchanged to preserve the real model comparison.
		request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(endpoint, "/")+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		request.Header.Set("Content-Type", "application/json")
		if token := r.Header.Get("Authorization"); token != "" {
			request.Header.Set("Authorization", token)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Logf("local model request failed: %T", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		raw, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if err := autopilotLiveCaptureFuzzer(body, raw, calls.Load()+1); err != nil {
			t.Errorf("Fuzzer identity capture failed (%T)", err)
		}
		if diagnostic, err := autopilotLiveReporterDiagnostic(body, raw); err != nil {
			t.Errorf("Reporter diagnostic failed (%T)", err)
		} else if diagnostic != nil {
			t.Logf("Reporter source/result diagnostic=%+v", *diagnostic)
		}
		if response.StatusCode == http.StatusOK {
			var envelope struct {
				Usage struct {
					Input  *int64 `json:"prompt_tokens"`
					Output *int64 `json:"completion_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(raw, &envelope) != nil || envelope.Usage.Input == nil || envelope.Usage.Output == nil || *envelope.Usage.Input < 0 || *envelope.Usage.Output < 0 {
				t.Error("live provider response omitted valid token usage")
			} else {
				out.inputTokens.Add(*envelope.Usage.Input)
				out.outputTokens.Add(*envelope.Usage.Output)
			}
		}
		t.Logf("actual local model call %d: HTTP %d bounded contract diagnostic=%+v", calls.Add(1), response.StatusCode, autopilotLiveDiagnose(body, raw))
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(raw)
	}))
	t.Cleanup(probe.Close)

	out.BaseURL = probe.URL + "/v1"
	return out
}

func (p *autopilotLiveModelProbe) Calls() int64              { return p.calls.Load() }
func (p *autopilotLiveModelProbe) ScriptedCalls() int64      { return p.scriptedCalls.Load() }
func (p *autopilotLiveModelProbe) CountRequests() int64      { return p.countRequests.Load() }
func (p *autopilotLiveModelProbe) MatchedGenerations() int64 { return p.matchedGenerations.Load() }
func (p *autopilotLiveModelProbe) InputTokens() int64        { return p.inputTokens.Load() }
func (p *autopilotLiveModelProbe) OutputTokens() int64       { return p.outputTokens.Load() }
func (p *autopilotLiveModelProbe) ForbidRequestValues(values ...string) {
	p.forbiddenMu.Lock()
	defer p.forbiddenMu.Unlock()
	for _, value := range values {
		if value != "" {
			p.forbidden = append(p.forbidden, value)
		}
	}
}
func (p *autopilotLiveModelProbe) Profiles(t *testing.T, backendID string) []byte {
	t.Helper()
	profile := map[string]any{"id": backendID, "enabled": true, "provider": "openai", "model": p.Model, "base_url": p.BaseURL, "api_key_env": "FFUUZZ_LIVE_LLM_API_KEY", "max_tokens": 2048, "context_tokens": p.ContextTokens, "timeout": "90s"}
	if p.PreflightMode != "" {
		profile["context_preflight"] = p.PreflightMode
	}
	raw, err := json.Marshal([]map[string]any{profile})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func (p *autopilotLiveModelProbe) Environment(t *testing.T, backendID string) []string {
	t.Helper()
	env := []string{"FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS=" + string(p.Profiles(t, backendID))}
	if secret, ok := os.LookupEnv("FFUUZZ_LIVE_LLM_API_KEY"); ok {
		env = append(env, "FFUUZZ_LIVE_LLM_API_KEY="+secret)
	}
	return env
}
func (p *autopilotLiveModelProbe) AssertAccounting(t *testing.T, reportCalls int64) {
	t.Helper()
	if p.Calls() == 0 || reportCalls != p.Calls()+p.ScriptedCalls() || p.reporterOnly && p.ScriptedCalls() == 0 || !p.reporterOnly && p.ScriptedCalls() != 0 {
		t.Fatal("live acceptance did not preserve declared real/scripted model boundary", reportCalls, p.Calls(), p.ScriptedCalls())
	}
	if p.PreflightMode == "llama_cpp" && (p.MatchedGenerations() != p.Calls()+p.ScriptedCalls() || p.CountRequests() < p.MatchedGenerations()) {
		t.Fatal("exact preflight was not exercised for every model generation")
	}
}
