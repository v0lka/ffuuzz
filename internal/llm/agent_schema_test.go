package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

func TestAgentFinalWirePreservesClosedSchemaRoleOrder(t *testing.T) {
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			Tools []struct {
				Function struct {
					Name       string
					Parameters struct{ Properties json.RawMessage }
				}
			}
		}
		if json.NewDecoder(r.Body).Decode(&sent) != nil || len(sent.Tools) != 2 {
			t.Error("invalid final wire tool envelope")
		} else {
			props := string(sent.Tools[0].Function.Parameters.Properties)
			role, id := strings.Index(props, `"role"`), strings.Index(props, `"id"`)
			if sent.Tools[0].Function.Name != "inspect_inputs" || role < 0 || id < 0 || role >= id {
				t.Error("final HTTP schema reordered the role choice after its identity")
			}
		}
		writeAgentEnvelope(t, w, agentEnvelope("inspect_inputs", `{"role":"triage","id":"owned"}`))
	}, AgentOptions{})
	request := agentRequest()
	request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"role":{"type":"string","enum":["triage"]},"id":{"type":"string"}},"required":["role","id"],"additionalProperties":false}`)
	if response, err := caller.Call(context.Background(), request); err != nil || response == nil {
		t.Fatal("ordered schema failed the actual SDK/transport path", err)
	}
}

func TestAgentSchemaOrderNeverRepairsChangedProviderConstraints(t *testing.T) {
	original := `{"type":"object","properties":{"role":{"type":"string","enum":["triage"]},"id":{"type":"string"}},"required":["role","id"],"additionalProperties":false}`
	for _, tc := range []struct {
		name, tool, parameters string
		valid                  bool
	}{
		{"equal", "inspect_inputs", original, true},
		{"changed_role", "inspect_inputs", strings.Replace(original, `"triage"`, `"recon"`, 1), false},
		{"unknown_tool", "foreign", original, false},
		{"missing_constraint", "inspect_inputs", strings.Replace(original, `,"additionalProperties":false`, "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &sdkAgentCallState{}
			request := agentRequest()
			request.Tools = request.Tools[:1]
			request.Tools[0].InputSchema = json.RawMessage(original)
			if _, err := prepareAgentRequest(request, state); err != nil {
				t.Fatal(err)
			}
			tools, _ := json.Marshal([]any{map[string]any{"type": "function", "function": map[string]any{"name": tc.tool, "parameters": json.RawMessage(tc.parameters)}}})
			fields := map[string]json.RawMessage{"tools": tools}
			err := state.preserveSchemaOrder(fields)
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrAgentProtocol) {
				t.Fatal("schema-order compatibility changed provider authority", err)
			}
			if !tc.valid && string(fields["tools"]) != string(tools) {
				t.Fatal("rejected provider constraints were rewritten")
			}
		})
	}
}

func TestAgentClosesNestedObjectSchemas(t *testing.T) {
	for _, kind := range []string{`"type":"object",`, `"type":["object","null"],`, ``} {
		t.Run(kind, func(t *testing.T) {
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				writeAgentEnvelope(t, w, agentEnvelope("inspect_inputs", `{"selection":{"limit":2,"target":"PRIVATE_TARGET"}}`))
			}, AgentOptions{})
			request := agentRequest()
			request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"selection":{` + kind + `"properties":{"limit":{"type":"integer"}}}}}`)
			if response, err := caller.Call(context.Background(), request); err == nil || response != nil {
				t.Fatal("nested extra field admitted", err)
			}
		})
	}
}

func TestAgentNumericArgumentsRemainBounded(t *testing.T) {
	for _, number := range []string{"1e999999999", "1e-999999999", "1e309", "1e-309", strings.Repeat("1", 129)} {
		t.Run(number[:min(len(number), 20)], func(t *testing.T) {
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				writeAgentEnvelope(t, w, agentEnvelope("inspect_inputs", `{"n":`+number+`}`))
			}, AgentOptions{})
			request := agentRequest()
			request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"n":{"type":"number","minimum":0,"maximum":1}},"required":["n"]}`)
			if response, err := caller.Call(context.Background(), request); err == nil || response != nil {
				t.Fatal("unsafe numeric argument admitted", err)
			}
		})
	}
}

func TestAgentCancellationDuringInference(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	var usage AgentCallUsage
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ok"}`))
	}, AgentOptions{UsageObserver: func(value AgentCallUsage) { usage = value }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := caller.Call(ctx, agentRequest()); done <- err }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("active cancellation identity lost", err)
	}
	if !usage.Attempted || !usage.Failed || !usage.Estimated || usage.OutputTokens != 128 {
		t.Fatal("cancelled inference reservation lost", usage)
	}
}

func TestAgentRejectedCompletionRetainsReportedUsage(t *testing.T) {
	var usage AgentCallUsage
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		envelope := agentEnvelope("finish", `{"answer":"ok"}`)
		envelope["choices"].([]any)[0].(map[string]any)["finish_reason"] = "length"
		writeAgentEnvelope(t, w, envelope)
	}, AgentOptions{UsageObserver: func(value AgentCallUsage) { usage = value }})
	if _, err := caller.Call(context.Background(), spark.ChatRequest{Messages: []spark.Message{{Role: "user", Content: "hello"}}}); err == nil {
		t.Fatal("truncated response admitted")
	}
	if usage.Estimated || !usage.Attempted || !usage.Failed || usage.InputTokens != 35 || usage.OutputTokens != 12 {
		t.Fatal("truncated result discarded reported usage", usage)
	}
}

func TestAgentPartialUsageRetainsKnownConsumption(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing_output", true: "invalid_output"}[invalid], func(t *testing.T) {
			var usage AgentCallUsage
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				envelope := agentEnvelope("finish", `{"answer":"ok"}`)
				counts := map[string]any{"prompt_tokens": 50_000}
				if invalid {
					counts["completion_tokens"] = -1
				}
				envelope["usage"] = counts
				writeAgentEnvelope(t, w, envelope)
			}, AgentOptions{UsageObserver: func(value AgentCallUsage) { usage = value }})
			_, err := caller.Call(context.Background(), agentRequest())
			if (err != nil) != invalid || !usage.Estimated || !usage.Attempted || usage.Failed != invalid || usage.InputTokens != 50_000 || usage.OutputTokens != 128 {
				t.Fatal("partial usage discarded known consumption", usage, err)
			}
		})
	}
}
