package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	spark "github.com/v0lka/sp4rk/llm"
)

var agentToolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type agentToolSchema struct {
	schema *jsonschema.Schema
	wire   json.RawMessage
}

// Bounded token parsing rejects duplicate keys before map decoding loses them.
func agentJSON(data []byte, maxBytes, maxDepth, maxNodes int) (any, error) {
	if !validAgentText(string(data), maxBytes) {
		return nil, errors.New("invalid agent JSON size or encoding")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	nodes := 0
	var value func(int) (any, error)
	value = func(depth int) (any, error) {
		nodes++
		if depth > maxDepth || nodes > maxNodes {
			return nil, errors.New("agent JSON exceeds structural limits")
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, errors.New("invalid agent JSON")
		}
		switch token {
		case json.Delim('{'):
			object := make(map[string]any)
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, errors.New("invalid agent JSON object")
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, errors.New("invalid agent JSON key")
				}
				if _, exists := object[key]; exists {
					return nil, errors.New("duplicate agent JSON key")
				}
				item, err := value(depth + 1)
				if err != nil {
					return nil, err
				}
				object[key] = item
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
				return nil, errors.New("invalid agent JSON object")
			}
			return object, nil
		case json.Delim('['):
			array := make([]any, 0)
			for decoder.More() {
				item, err := value(depth + 1)
				if err != nil {
					return nil, err
				}
				array = append(array, item)
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
				return nil, errors.New("invalid agent JSON array")
			}
			return array, nil
		default:
			if _, delimiter := token.(json.Delim); delimiter {
				return nil, errors.New("invalid agent JSON value")
			}
			if number, numeric := token.(json.Number); numeric {
				text := string(number)
				parsed, parseErr := strconv.ParseFloat(text, 64)
				if len(text) > 128 || parseErr != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
					return nil, errors.New("agent JSON number exceeds limits")
				}
				if exponentIndex := strings.IndexAny(text, "eE"); exponentIndex >= 0 {
					exponent, exponentErr := strconv.Atoi(text[exponentIndex+1:])
					if exponentErr != nil || exponent < -308 || exponent > 308 {
						return nil, errors.New("agent JSON exponent exceeds limits")
					}
				}
			}
			return token, nil
		}
	}
	result, err := value(0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing agent JSON data")
	}
	return result, nil
}

// Schema references are deliberately outside the finite v1 tool contract. This
// also prevents SDK schema sanitization from expanding a recursive reference.
func closeAgentSchema(value any) error {
	switch item := value.(type) {
	case map[string]any:
		for key, child := range item {
			if key == "$ref" || key == "$dynamicRef" || key == "$recursiveRef" || key == "$id" {
				return errors.New("agent schema references are unsupported")
			}
			if err := closeAgentSchema(child); err != nil {
				return err
			}
		}
		objectSchema := item["type"] == "object" || item["properties"] != nil
		if types, union := item["type"].([]any); union {
			for _, kind := range types {
				if kind == "object" {
					objectSchema = true
				}
			}
		}
		if objectSchema {
			if extra, exists := item["additionalProperties"]; exists && extra != false {
				return errors.New("agent schema must declare finite object properties")
			}
			item["additionalProperties"] = false
		}
	case []any:
		for _, child := range item {
			if err := closeAgentSchema(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func compileAgentSchema(raw json.RawMessage) (*jsonschema.Schema, json.RawMessage, error) {
	value, err := agentJSON(raw, maxAgentSchemaBytes, 16, 4096)
	if err != nil {
		return nil, nil, errors.New("invalid agent tool schema")
	}
	object, ok := value.(map[string]any)
	if !ok || object["type"] != "object" {
		return nil, nil, errors.New("agent tool schema must describe an object")
	}
	original, err := json.Marshal(value)
	if err != nil {
		return nil, nil, errors.New("invalid agent tool schema")
	}
	if err := closeAgentSchema(value); err != nil {
		return nil, nil, err
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(nil) // No file or network resolution is permitted.
	const resource = "https://ffuuzz.invalid/agent-tool-schema"
	if compiler.AddResource(resource, value) != nil {
		return nil, nil, errors.New("invalid agent tool schema")
	}
	schema, err := compiler.Compile(resource)
	if err != nil {
		return nil, nil, errors.New("invalid agent tool schema")
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, nil, errors.New("invalid agent tool schema")
	}
	if bytes.Equal(original, canonical) {
		var wire bytes.Buffer
		if json.Compact(&wire, raw) != nil {
			return nil, nil, errors.New("invalid agent tool schema")
		}
		return schema, wire.Bytes(), nil
	}
	return schema, canonical, nil
}

func prepareAgentRequest(request spark.ChatRequest, state *sdkAgentCallState) (spark.ChatRequest, error) {
	if len(request.Messages) == 0 || len(request.Messages) > 512 || len(request.Tools) > maxAgentTools {
		return request, errors.New("invalid agent request bounds")
	}
	request.Messages = append([]spark.Message(nil), request.Messages...)
	messageBytes := 0
	for index, message := range request.Messages {
		if message.Role != "system" && message.Role != "user" && message.Role != "assistant" && message.Role != "tool" || len(message.ContentBlocks) != 0 {
			return request, errors.New("unsupported agent message")
		}
		if !validAgentText(message.Content, maxPromptBytes) || len(message.ToolCalls) > 1 || !validAgentText(message.ToolCallID, 128) {
			return request, errors.New("invalid agent message")
		}
		messageBytes += len(message.Content) + len(message.ToolCallID) + 16
		message.ReasoningContent, message.ReasoningItems = "", nil
		message.ToolCalls = append([]spark.ToolCall(nil), message.ToolCalls...)
		for callIndex, call := range message.ToolCalls {
			if message.Role != "assistant" || !agentToolName.MatchString(call.Name) || call.ID == "" || !validAgentText(call.ID, 128) {
				return request, errors.New("invalid historical agent tool call")
			}
			value, err := agentJSON(call.Input, maxAgentTextBytes, 16, 4096)
			if _, object := value.(map[string]any); err != nil || !object {
				return request, errors.New("invalid historical agent tool arguments")
			}
			call.Input = append(json.RawMessage(nil), call.Input...)
			message.ToolCalls[callIndex] = call
			messageBytes += len(call.ID) + len(call.Name) + len(call.Input)
		}
		request.Messages[index] = message
	}
	if messageBytes > maxPromptBytes {
		return request, errors.New("agent messages exceed size limit")
	}
	state.messageBytes = messageBytes
	request.Tools = append([]spark.ToolDefinition(nil), request.Tools...)
	state.tools = make(map[string]agentToolSchema, len(request.Tools))
	schemaBytes := 0
	for index, definition := range request.Tools {
		if !agentToolName.MatchString(definition.Name) || !validAgentText(definition.Description, maxAgentTextBytes) {
			return request, errors.New("invalid agent tool definition")
		}
		if _, duplicate := state.tools[definition.Name]; duplicate {
			return request, errors.New("duplicate agent tool definition")
		}
		schema, canonical, err := compileAgentSchema(definition.InputSchema)
		if err != nil {
			return request, err
		}
		definition.InputSchema = canonical
		request.Tools[index] = definition
		state.tools[definition.Name] = agentToolSchema{schema: schema, wire: spark.SanitizeSchemaForOpenAINonStrict(canonical)}
		schemaBytes += len(canonical) + len(definition.Description) + len(definition.Name)
	}
	if schemaBytes > maxPromptBytes {
		return request, errors.New("agent tools exceed size limit")
	}
	if state.requireFinish {
		if _, finish := state.tools["finish"]; !finish && (!state.allowDeferredFinish || state.structuredFinish || len(state.tools) == 0) {
			return request, errors.New("child agent requires the finish tool")
		}
	}
	return request, nil
}

func (s *sdkAgentCallState) validateCall(call spark.ToolCall) error {
	definition, exists := s.tools[call.Name]
	if !exists || call.ID == "" || !validAgentText(call.ID, 128) {
		return ErrAgentProtocol
	}
	value, err := agentJSON(call.Input, maxAgentTextBytes, 16, 4096)
	object, ok := value.(map[string]any)
	if err != nil || !ok || definition.schema.Validate(value) != nil {
		return ErrAgentArguments
	}
	if call.Name == "finish" {
		if s.structuredFinish {
			// Only a genuine native call with arguments validated against the
			// host's advertised schema reaches this branch. No text parsing or
			// synthetic finish is performed by the provider adapter.
			if len(object) == 0 {
				return ErrAgentArguments
			}
			return nil
		}
		answer, ok := object["answer"].(string)
		if !ok || len(object) != 1 || strings.TrimSpace(answer) == "" || !validAgentText(answer, maxAgentTextBytes) {
			return ErrAgentArguments
		}
	}
	return nil
}
