package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"
)

type sdkCallPolicyKey struct{}
type sdkCallPolicy struct {
	responseFormat json.RawMessage
	final          *sdkFinalText
	agent          *sdkAgentCallState
}
type sdkFinalText struct {
	content  string
	received bool
	failure  error
}

// JSON string escaping may expand the already bounded prompt up to sixfold.
const maxSDKRequestBytes = 8 * maxPromptBytes

// sp4rk v0.15 has no response-format or underlying SDK retry options. This
// boundary preserves FFUUZZ's per-call grammar and single-exchange contract;
// sp4rk still constructs requests and decodes the provider response.
type sdkContractTransport struct {
	base     http.RoundTripper
	endpoint string
}

func (t sdkContractTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.exchange(req)
	if err != nil {
		// Retain the sanitized transport failure on this call before the SDK wraps it.
		if policy, ok := req.Context().Value(sdkCallPolicyKey{}).(sdkCallPolicy); ok {
			if policy.final != nil {
				policy.final.failure = err
			}
			if policy.agent != nil {
				policy.agent.failure = err
			}
		}
		// The nested SDK retries transport errors by default. Give it a terminal,
		// application-owned failure instead; providerError preserves ctx cancellation.
		// Neither upstream error bodies nor request data enter SDK diagnostics.
		return &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request",
			Header: http.Header{"Content-Type": {"application/json"}, "X-Should-Retry": {"false"}},
			Body:   io.NopCloser(bytes.NewBufferString(`{"error":{"message":"llm provider request failed"}}`)), Request: req}, nil
	}
	resp.Header = resp.Header.Clone()
	resp.Header.Set("X-Should-Retry", "false")
	return resp, nil
}

func (t sdkContractTransport) exchange(req *http.Request) (*http.Response, error) {
	policy, ok := req.Context().Value(sdkCallPolicyKey{}).(sdkCallPolicy)
	if !ok || (policy.final == nil) == (policy.agent == nil) || req.Method != http.MethodPost || req.URL.String() != t.endpoint || req.Body == nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("unexpected llm sdk request")
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, maxSDKRequestBytes+1))
	_ = req.Body.Close()
	if err != nil || len(data) > maxSDKRequestBytes {
		return nil, errors.New("invalid llm sdk request size")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, errors.New("invalid llm sdk request")
	}
	// Retain the OpenAI-compatible budget dialect used by existing FFUUZZ profiles.
	fields["max_tokens"] = fields["max_completion_tokens"]
	delete(fields, "max_completion_tokens")
	if len(policy.responseFormat) > 0 {
		fields["response_format"] = policy.responseFormat
	}
	if policy.agent != nil {
		fields["stream"] = json.RawMessage("false")
		fields["parallel_tool_calls"] = json.RawMessage("false")
		delete(fields, "response_format")
		// sp4rk v0.15 does not expose tool_choice. Match the existing per-call
		// native completion policy on the wire; auxiliary text calls keep the
		// provider default and never inherit another call's tool requirement.
		if policy.agent.requireFinish {
			fields["tool_choice"] = json.RawMessage(`"required"`)
		} else {
			delete(fields, "tool_choice")
		}
		if err := policy.agent.preserveSchemaOrder(fields); err != nil {
			return nil, err
		}
		if err := policy.agent.injectPrivateReasoning(fields); err != nil {
			return nil, err
		}
	}
	data, err = json.Marshal(fields)
	if err != nil {
		return nil, errors.New("invalid llm sdk request")
	}
	if len(data) > maxSDKRequestBytes {
		return nil, ErrContextLimit
	}
	forward := req.Clone(req.Context())
	// The nested SDK reads hosted account headers from process environment.
	// Only credentials configured on this FFUUZZ profile may reach the model.
	forward.Header.Del("OpenAI-Organization")
	forward.Header.Del("OpenAI-Project")
	forward.Body = io.NopCloser(bytes.NewReader(data))
	forward.ContentLength = int64(len(data))
	forward.GetBody = nil
	if policy.agent != nil && policy.agent.prepareDispatch != nil {
		if policy.agent.dispatchPrepared {
			return nil, errors.New("agent dispatch cannot be repeated")
		}
		policy.agent.dispatchPrepared = true
		ctx, err := policy.agent.prepareDispatch(forward, data)
		if err != nil {
			// Host admission and context preflight errors retain their identity;
			// provider error sanitization must not erase Stop or budget failures.
			policy.agent.dispatchError = err
			return nil, err
		}
		forward = forward.Clone(ctx)
		if err := forward.Context().Err(); err != nil {
			policy.agent.dispatchError = err
			return nil, err
		}
	}
	if policy.agent != nil {
		policy.agent.usage.Attempted = true
	}
	resp, err := t.base.RoundTrip(forward)
	if err != nil {
		return nil, err
	}
	// The inner transport has already bounded and buffered the envelope.
	data, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if policy.agent != nil {
		if err != nil {
			return nil, errors.New("invalid agent provider response")
		}
		data, err = policy.agent.envelope(data)
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		resp.ContentLength = int64(len(data))
		return resp, nil
	}
	content, complete := sdkTextEnvelope(data)
	if err != nil || !complete {
		return nil, errors.New("llm provider did not return one complete text answer")
	}
	policy.final.content, policy.final.received = content, true
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

// sp4rk normalizes only the first choice and omits refusal/legacy function-call
// fields. Reject those envelopes before normalization can discard that evidence.
func sdkTextEnvelope(data []byte) (string, bool) {
	// Reject damaged bytes before JSON decoding can silently replace them.
	if !utf8.Valid(data) {
		return "", false
	}
	var envelope struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role         string            `json:"role"`
				Content      string            `json:"content"`
				Refusal      string            `json:"refusal"`
				FunctionCall json.RawMessage   `json:"function_call"`
				ToolCalls    []json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &envelope) != nil || len(envelope.Choices) != 1 {
		return "", false
	}
	c := envelope.Choices[0]
	return c.Message.Content, c.FinishReason == "stop" && c.Message.Role == "assistant" && c.Message.Refusal == "" &&
		(len(c.Message.FunctionCall) == 0 || string(c.Message.FunctionCall) == "null") && len(c.Message.ToolCalls) == 0
}
