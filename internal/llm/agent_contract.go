package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	spark "github.com/v0lka/sp4rk/llm"
)

type sdkAgentCallState struct {
	tools               map[string]agentToolSchema
	requireFinish       bool
	allowDeferredFinish bool
	structuredFinish    bool
	messageBytes        int
	privateSnapshot     *agentPrivateSnapshot
	privateField        string
	privateText         string
	message             spark.Message
	usage               AgentCallUsage
	received            bool
	failure             error
	prepareDispatch     func(*http.Request, []byte) (context.Context, error)
	dispatchPrepared    bool
	dispatchError       error
}

// Capture usage before rejecting incomplete or unsafe tool output. SDK response
// conversion discards fields needed for admission and missing-usage provenance.
func (s *sdkAgentCallState) envelope(data []byte) ([]byte, error) {
	value, err := agentJSON(data, maxProviderResponseBytes, 24, 16384)
	if err != nil {
		return nil, ErrAgentProtocol
	}
	root, ok := value.(map[string]any)
	if !ok {
		return nil, ErrAgentProtocol
	}
	if err := s.captureUsage(root["usage"]); err != nil {
		return nil, err
	}
	if root["error"] != nil {
		return nil, ErrAgentProtocol
	}
	choices, ok := root["choices"].([]any)
	if !ok || len(choices) != 1 {
		return nil, ErrAgentProtocol
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return nil, ErrAgentProtocol
	}
	if choice["finish_reason"] == "length" {
		return nil, ErrAgentOutputIncomplete
	}
	message, ok := choice["message"].(map[string]any)
	if !ok || message["role"] != "assistant" {
		return nil, ErrAgentProtocol
	}
	if refusal := message["refusal"]; refusal != nil && refusal != "" {
		return nil, ErrAgentRefused
	}
	if message["function_call"] != nil {
		return nil, ErrAgentProtocol
	}
	content := ""
	if message["content"] != nil {
		var valid bool
		content, valid = message["content"].(string)
		if !valid {
			return nil, ErrAgentProtocol
		}
	}
	if !validAgentText(content, maxAgentTextBytes) {
		return nil, ErrAgentProtocol
	}
	calls := []any(nil)
	if message["tool_calls"] != nil {
		var valid bool
		calls, valid = message["tool_calls"].([]any)
		if !valid {
			return nil, ErrAgentProtocol
		}
	}
	s.message = spark.Message{Role: "assistant", Content: content}
	canonicalMessage := map[string]any{"role": "assistant", "content": content}
	if len(calls) == 0 {
		if choice["finish_reason"] != "stop" || s.requireFinish || strings.TrimSpace(content) == "" {
			return nil, ErrAgentToolMissing
		}
	} else {
		if len(calls) != 1 || choice["finish_reason"] != "tool_calls" {
			return nil, ErrAgentProtocol
		}
		call, ok := calls[0].(map[string]any)
		if !ok || len(call) != 3 || call["type"] != "function" {
			return nil, ErrAgentProtocol
		}
		function, ok := call["function"].(map[string]any)
		if !ok || len(function) != 2 {
			return nil, ErrAgentProtocol
		}
		id, idOK := call["id"].(string)
		name, nameOK := function["name"].(string)
		arguments, argumentsOK := function["arguments"].(string)
		if !idOK || !nameOK || !argumentsOK {
			return nil, ErrAgentProtocol
		}
		toolCall := spark.ToolCall{ID: id, Name: name, Input: json.RawMessage(arguments)}
		if err := s.validateCall(toolCall); err != nil {
			return nil, err
		}
		s.message.ToolCalls = []spark.ToolCall{toolCall}
		canonicalMessage["tool_calls"] = calls
	}
	if err := s.capturePrivateReasoning(message); err != nil {
		return nil, err
	}
	s.received = true
	// Preserve only the admitted envelope. In particular reasoning_content,
	// reasoning and auxiliary provider fields cannot reach Executor history.
	canonical := map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": choice["finish_reason"], "message": canonicalMessage}}}
	if !s.usage.Estimated {
		canonical["usage"] = map[string]int{"prompt_tokens": s.usage.InputTokens, "completion_tokens": s.usage.OutputTokens}
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return nil, ErrAgentProtocol
	}
	return encoded, nil
}

func (s *sdkAgentCallState) captureUsage(value any) error {
	if value == nil {
		return nil
	}
	usage, ok := value.(map[string]any)
	if !ok {
		return ErrAgentProtocol
	}
	counts := [2]int{s.usage.InputTokens, s.usage.OutputTokens}
	complete := true
	invalid := false
	for index, name := range []string{"prompt_tokens", "completion_tokens"} {
		value, exists := usage[name]
		if !exists || value == nil {
			complete = false
			continue
		}
		number, ok := value.(json.Number)
		if !ok {
			complete, invalid = false, true
			continue
		}
		count, err := number.Int64()
		if err != nil || count < 0 || count > 1_000_000_000 {
			complete, invalid = false, true
			continue
		}
		counts[index] = int(count)
	}
	// Keep trustworthy components even when another component is absent or
	// invalid; a smaller local estimate must not erase reported consumption.
	s.usage.InputTokens, s.usage.OutputTokens = counts[0], counts[1]
	s.usage.Estimated = !complete
	if invalid {
		return ErrAgentProtocol
	}
	return nil
}
