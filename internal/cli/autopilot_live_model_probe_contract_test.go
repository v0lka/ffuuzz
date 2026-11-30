package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAutopilotLiveModelProbePreservesFinalWireAndAccounting(t *testing.T) {
	const token = "SYNTHETIC_PROBE_AUTH"
	body := []byte(`{"model":"fixture","messages":[],"tools":[{"type":"function","function":{"name":"get_endpoint_tree","parameters":{"type":"object","additionalProperties":false}}}],"tool_choice":"required"}`)
	response := []byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"call1","type":"function","function":{"name":"get_endpoint_tree","arguments":"{}"}}]}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`)
	var counts, generations atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("forwarding changed authentication")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("request body unavailable")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions/input_tokens":
			if r.Method != "POST" || !bytes.Equal(raw, body) {
				t.Error("count request changed final wire")
			}
			counts.Add(1)
			_, _ = w.Write([]byte(`{"input_tokens":4}`))
		case "/v1/chat/completions":
			if r.Method != "POST" || !bytes.Equal(raw, body) {
				t.Error("generation changed counted wire")
			}
			generations.Add(1)
			_, _ = w.Write(response)
		default:
			t.Error("unexpected upstream route")
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("FFUUZZ_LIVE_LLM_BASE_URL", upstream.URL+"/v1")
	t.Setenv("FFUUZZ_LIVE_LLM_MODEL", "fixture")
	t.Setenv("FFUUZZ_LIVE_LLM_CONTEXT_TOKENS", "16384")
	t.Setenv("FFUUZZ_LIVE_LLM_CONTEXT_PREFLIGHT", "llama_cpp")
	t.Setenv("FFUUZZ_LIVE_LLM_API_KEY", token)
	probe := autopilotNewLiveModelProbe(t, false)
	probe.ForbidRequestValues("SYNTHETIC_PRIVATE_VALUE")
	client := &http.Client{Timeout: 2 * time.Second}
	for _, path := range []string{"/chat/completions/input_tokens", "/chat/completions"} {
		req, err := http.NewRequest("POST", probe.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		got, err := client.Do(req)
		if err != nil {
			t.Fatal("proxy request failed")
		}
		data, err := io.ReadAll(got.Body)
		_ = got.Body.Close()
		if err != nil || got.StatusCode != 200 {
			t.Fatal("proxy rejected valid final wire")
		}
		if path == "/chat/completions" && !bytes.Equal(data, response) {
			t.Fatal("proxy rewrote native model response")
		}
	}
	if counts.Load() != 1 || generations.Load() != 1 || probe.Calls() != 1 || probe.ScriptedCalls() != 0 || probe.CountRequests() != 1 || probe.MatchedGenerations() != 1 {
		t.Fatal("probe accounting lost its native boundary")
	}
	probe.AssertAccounting(t, 1)
	if probe.InputTokens() != 4 || probe.OutputTokens() != 2 {
		t.Fatal("live probe lost actual provider token accounting")
	}
	var profiles []map[string]any
	if err := json.Unmarshal(probe.Profiles(t, "acceptance"), &profiles); err != nil || len(profiles) != 1 {
		t.Fatal("profile encoding failed", err)
	}
	p := profiles[0]
	if p["base_url"] != probe.BaseURL || p["model"] != "fixture" || p["max_tokens"] != float64(2048) || p["context_tokens"] != float64(16384) || p["timeout"] != "90s" || p["context_preflight"] != "llama_cpp" {
		t.Fatal("shared probe changed fixed inference profile")
	}
	env := probe.Environment(t, "acceptance")
	if len(env) != 3 || env[0] != "FFUUZZ_AUTOPILOT_ENABLED=true" {
		t.Fatal("shared live environment omitted required capability")
	}
}
