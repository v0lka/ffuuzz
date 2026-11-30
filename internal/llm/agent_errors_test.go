package llm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAgentFailureCategoriesKeepUsageAndNeverRepeatOrLeakProviderText(t *testing.T) {
	for _, name := range []string{"missing_tool", "invalid_arguments", "unknown_tool", "refusal", "truncated", "invalid_envelope", "provider_rejected"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			var usage []AgentCallUsage
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				value := agentEnvelope("inspect_inputs", `{"selection":{"limit":1}}`)
				choice := value["choices"].([]any)[0].(map[string]any)
				message := choice["message"].(map[string]any)
				switch name {
				case "missing_tool":
					choice["finish_reason"], message["tool_calls"] = "stop", []any{}
				case "invalid_arguments":
					value = agentEnvelope("inspect_inputs", `{"selection":{"limit":100,"PRIVATE_PROVIDER_TEXT":"secret"}}`)
				case "unknown_tool":
					value = agentEnvelope("PRIVATE_PROVIDER_TOOL", `{}`)
				case "refusal":
					message["refusal"] = "PRIVATE_PROVIDER_TEXT"
				case "truncated":
					choice["finish_reason"] = "length"
				case "invalid_envelope":
					value["choices"] = "PRIVATE_PROVIDER_TEXT"
				case "provider_rejected":
					w.WriteHeader(http.StatusBadRequest)
					value = map[string]any{"error": map[string]any{"message": "PRIVATE_PROVIDER_TEXT"}}
				}
				writeAgentEnvelope(t, w, value)
			}, AgentOptions{RequireExplicitFinish: true, UsageObserver: func(value AgentCallUsage) { usage = append(usage, value) }})
			_, err := caller.Call(context.Background(), agentRequest())
			want := map[string]string{"missing_tool": "MODEL_TOOL_CALL_MISSING", "invalid_arguments": "MODEL_ARGUMENTS_INVALID", "unknown_tool": "MODEL_PROTOCOL_INVALID", "refusal": "MODEL_REFUSED", "truncated": "MODEL_OUTPUT_INCOMPLETE", "invalid_envelope": "MODEL_PROTOCOL_INVALID", "provider_rejected": "MODEL_REQUEST_REJECTED"}[name]
			var failure interface{ ModelFailureCode() string }
			if err == nil || !errors.As(err, &failure) || failure.ModelFailureCode() != want || strings.Contains(err.Error(), "PRIVATE_") || calls.Load() != 1 || len(usage) != 1 || !usage[0].Attempted || !usage[0].Failed {
				t.Fatal("failure lost its safe category/accounting or retried", err, calls.Load(), usage)
			}
			if name != "provider_rejected" && (usage[0].InputTokens != 35 || usage[0].OutputTokens != 12 || usage[0].Estimated) {
				t.Fatal("rejected response erased trustworthy usage", usage)
			}
		})
	}
}
