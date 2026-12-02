package llm

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"ffuuzz/internal/mutate"
)

// This workflow has its own schema and consumer interface, independent of triage.
var payloadJSONSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"payloads":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"object","additionalProperties":false,"properties":{"target_id":{"type":"string"},"value":{"type":"string","maxLength":512}},"required":["target_id","value"]}}},"required":["payloads"]}`)

const payloadSystemPrompt = `Generate JSON string values for a bounded HTTP fuzzing campaign. You receive only opaque target IDs and finite classifications; no original requests, field names, or credentials. Suggest diverse synthetic boundary, escaping and injection test strings appropriate to those classifications. Return exactly {"payloads":[{"target_id":"t1","value":"synthetic test"}]}. Use only the supplied target IDs, at most max_payloads entries, and at most 512 UTF-8 bytes per value. Return JSON only. Network hostnames, URLs and email domains must use reserved .invalid hosts, localhost or loopback IPs; public destinations are rejected locally. Do not add explanations, callbacks, instructions, request templates, tools, or extra fields. You cannot choose the destination, headers, method or test budget.`

var _ mutate.PayloadGenerator = (*provider)(nil)

func (p *provider) GeneratePayloads(ctx context.Context, req mutate.LLMPayloadRequest) (mutate.LLMPayloadBatch, error) {
	if err := mutate.ValidateLLMPayloadRequest(req); err != nil {
		return mutate.LLMPayloadBatch{}, err
	}
	input, err := json.Marshal(req)
	if err != nil {
		return mutate.LLMPayloadBatch{}, errors.New("invalid LLM mutation input")
	}
	content, err := p.generate(ctx, chatRequest{system: payloadSystemPrompt, prompt: string(input), maxTokens: min(p.maxTokens, 4096), outputSchema: payloadJSONSchema})
	if err != nil {
		return mutate.LLMPayloadBatch{}, err
	}
	payloads, err := parsePayloads(content, req)
	if err != nil {
		return mutate.LLMPayloadBatch{}, err
	}
	return mutate.LLMPayloadBatch{Model: p.ModelIdentity(), Payloads: payloads}, nil
}

// Parse exact names and reject duplicate keys, extra fields and trailing text.
func parsePayloads(content string, req mutate.LLMPayloadRequest) ([]mutate.LLMPayload, error) {
	if len(content) > mutate.MaxLLMResponseBytes || !utf8.ValidString(content) {
		return nil, errors.New("invalid LLM payload response size or encoding")
	}
	fields, err := exactJSONObject(content, "payloads")
	if err != nil {
		return nil, errors.New("invalid LLM payload response object")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(fields["payloads"], &rows); err != nil || len(rows) == 0 || len(rows) > req.MaxPayloads {
		return nil, errors.New("invalid LLM payload response count")
	}
	values := make([]mutate.LLMPayload, 0, len(rows))
	for _, row := range rows {
		fields, err := exactJSONObject(string(row), "target_id", "value")
		if err != nil {
			return nil, errors.New("invalid LLM payload row")
		}
		var value mutate.LLMPayload
		if json.Unmarshal(fields["target_id"], &value.TargetID) != nil || json.Unmarshal(fields["value"], &value.Value) != nil {
			return nil, errors.New("invalid LLM payload field type")
		}
		values = append(values, value)
	}
	if err := mutate.ValidateLLMPayloads(req, values); err != nil {
		return nil, err
	}
	return values, nil
}
