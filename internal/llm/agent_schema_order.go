package llm

import (
	"encoding/json"
	"reflect"
)

// sp4rk's OpenAI provider converts parameters to maps after sanitizing them.
// Restore declared key order only when its final schema is structurally equal
// to the admitted sanitized schema. This runs before exact token preflight.
func (s *sdkAgentCallState) preserveSchemaOrder(fields map[string]json.RawMessage) error {
	var tools []map[string]json.RawMessage
	if raw := fields["tools"]; len(raw) > 0 && json.Unmarshal(raw, &tools) != nil {
		return ErrAgentProtocol
	}
	if len(tools) != len(s.tools) {
		return ErrAgentProtocol
	}
	if len(tools) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		var kind string
		var function map[string]json.RawMessage
		if json.Unmarshal(tool["type"], &kind) != nil || kind != "function" || json.Unmarshal(tool["function"], &function) != nil {
			return ErrAgentProtocol
		}
		var name string
		if json.Unmarshal(function["name"], &name) != nil || seen[name] {
			return ErrAgentProtocol
		}
		admitted, ok := s.tools[name]
		if !ok || len(admitted.wire) == 0 {
			return ErrAgentProtocol
		}
		actual, err := agentJSON(function["parameters"], maxAgentSchemaBytes, 16, 4096)
		if err != nil {
			return ErrAgentProtocol
		}
		expected, err := agentJSON(admitted.wire, maxAgentSchemaBytes, 16, 4096)
		if err != nil || !reflect.DeepEqual(actual, expected) {
			return ErrAgentProtocol
		}
		function["parameters"] = admitted.wire
		encoded, err := json.Marshal(function)
		if err != nil {
			return ErrAgentProtocol
		}
		tool["function"] = encoded
		seen[name] = true
	}
	encoded, err := json.Marshal(tools)
	if err != nil {
		return ErrAgentProtocol
	}
	fields["tools"] = encoded
	return nil
}
