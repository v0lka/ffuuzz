package roles

import (
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
)

// ParseNativeResult separates model-facing background-operation identities from
// HTTP input selectors. It renames a field, never supplies or repairs an ID.
// Stored/public v1 results retain their canonical operation_refs field.
func ParseNativeResult(roleID, raw string) (*contract.RoleResult, error) {
	if roleID != "fuzzer" {
		return ParseResult(roleID, raw)
	}
	if len(raw) > maxRoleBytes {
		return nil, contract.ErrRoleResult
	}
	if _, err := ParseToolJSON([]byte(raw)); err != nil {
		return nil, contract.ErrRoleResult
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &envelope) != nil {
		return nil, contract.ErrRoleResult
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(envelope["data"], &data) != nil {
		return nil, contract.ErrRoleResult
	}
	refs, present := data["background_operation_refs"]
	if !present || data["operation_refs"] != nil {
		return nil, contract.ErrRoleResult
	}
	delete(data, "background_operation_refs")
	data["operation_refs"] = refs
	canonical, err := json.Marshal(data)
	if err != nil {
		return nil, contract.ErrRoleResult
	}
	envelope["data"] = canonical
	canonical, err = json.Marshal(envelope)
	if err != nil {
		return nil, contract.ErrRoleResult
	}
	return ParseResult(roleID, string(canonical))
}
