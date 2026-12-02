package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/roles"
)

// The native single-input reader has no subject selector. Multi-input schemas
// retain it; fixture models inspect the actual schema rather than guessing.
func autopilotProductReconReadArguments(raw json.RawMessage, snapshot string, limit int) (map[string]any, error) {
	var descriptor struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(raw, &descriptor) != nil || descriptor.Properties["offset"] == nil || descriptor.Properties["limit"] == nil {
		return nil, errors.New("Recon fixture is missing the actual bounded reader schema")
	}
	arguments := map[string]any{"offset": 0, "limit": limit}
	if _, selectable := descriptor.Properties["snapshot_id"]; selectable {
		arguments["snapshot_id"] = snapshot
	}
	schema, _, err := roles.CompileToolSchema(raw)
	if err != nil || schema.Validate(arguments) != nil {
		return nil, errors.New("Recon fixture arguments do not match the actual bound reader")
	}
	return arguments, nil
}

func TestAutopilotProductReconCopiesOnlyActualReaderArguments(t *testing.T) {
	const selected = "11111111-1111-4111-8111-111111111111"
	for _, multiple := range []bool{false, true} {
		properties := map[string]any{"offset": map[string]any{"type": "integer", "minimum": 0}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 16}}
		required := []string{}
		if multiple {
			properties["snapshot_id"] = map[string]any{"type": "string", "enum": []string{selected, "22222222-2222-4222-8222-222222222222"}}
			required = append(required, "snapshot_id")
		}
		raw, _ := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false})
		arguments, err := autopilotProductReconReadArguments(raw, selected, 16)
		if err != nil || arguments["offset"] != 0 || arguments["limit"] != 16 {
			t.Fatal("bounded paging arguments were not retained", arguments, err)
		}
		id, exists := arguments["snapshot_id"]
		if exists != multiple || multiple && id != selected {
			t.Fatal("fixture invented a single-input selector or omitted a required multi-input subject", arguments)
		}
		if _, err := autopilotProductReconReadArguments(raw, selected, 100); err == nil {
			t.Fatal("fixture silently broadened the actual reader page limit")
		}
	}
	if _, err := autopilotProductReconReadArguments(nil, selected, 16); err == nil {
		t.Fatal("missing actual schema produced an invented fallback")
	}
}
