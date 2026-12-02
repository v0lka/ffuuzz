package roles

import (
	"bytes"
	"encoding/json"
	"io"
	"math"

	"ffuuzz/internal/autopilot/contract"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Bounded token parsing rejects duplicate keys before map decoding loses them.
func runnerJSON(raw []byte) (any, error) {
	if len(raw) == 0 || !runnerText(string(raw), 32<<10) {
		return nil, contract.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	nodes := 0
	var parse func(int) (any, error)
	parse = func(depth int) (any, error) {
		nodes++
		if depth > 16 || nodes > 4096 {
			return nil, contract.ErrInvalid
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, contract.ErrInvalid
		}
		switch token {
		case json.Delim('{'):
			object := make(map[string]any)
			for decoder.More() {
				keyToken, err := decoder.Token()
				key, ok := keyToken.(string)
				if err != nil || !ok {
					return nil, contract.ErrInvalid
				}
				if _, exists := object[key]; exists {
					return nil, contract.ErrInvalid
				}
				value, err := parse(depth + 1)
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
				return nil, contract.ErrInvalid
			}
			return object, nil
		case json.Delim('['):
			array := make([]any, 0)
			for decoder.More() {
				value, err := parse(depth + 1)
				if err != nil {
					return nil, err
				}
				array = append(array, value)
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
				return nil, contract.ErrInvalid
			}
			return array, nil
		default:
			if _, delimiter := token.(json.Delim); delimiter {
				return nil, contract.ErrInvalid
			}
			if number, ok := token.(json.Number); ok {
				value, err := number.Float64()
				if err != nil || math.IsInf(value, 0) || math.IsNaN(value) || len(number) > 128 {
					return nil, contract.ErrInvalid
				}
			}
			return token, nil
		}
	}
	value, err := parse(0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, contract.ErrInvalid
	}
	return value, nil
}

func runnerSchema(raw []byte) (*jsonschema.Schema, json.RawMessage, error) {
	value, err := runnerJSON(raw)
	object, ok := value.(map[string]any)
	if err != nil || !ok || object["type"] != "object" {
		return nil, nil, contract.ErrInvalid
	}
	var closeSchema func(any) bool
	changed := false
	closeSchema = func(value any) bool {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				if key == "$ref" || key == "$dynamicRef" || key == "$recursiveRef" || key == "$id" || !closeSchema(child) {
					return false
				}
			}
			objectSchema := value["type"] == "object" || value["properties"] != nil
			if types, ok := value["type"].([]any); ok {
				for _, kind := range types {
					if kind == "object" {
						objectSchema = true
					}
				}
			}
			if objectSchema {
				if extra, exists := value["additionalProperties"]; exists && extra != false {
					return false
				}
				if _, exists := value["additionalProperties"]; !exists {
					changed = true
				}
				value["additionalProperties"] = false
			}
		case []any:
			for _, child := range value {
				if !closeSchema(child) {
					return false
				}
			}
		}
		return true
	}
	if !closeSchema(value) {
		return nil, nil, contract.ErrInvalid
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(nil)
	const resource = "https://ffuuzz.invalid/role-tool-schema"
	if err := compiler.AddResource(resource, value); err != nil {
		return nil, nil, contract.ErrInvalid
	}
	schema, err := compiler.Compile(resource)
	if err != nil {
		return nil, nil, contract.ErrInvalid
	}
	// Owned closed schemas already have the compiled shape. Preserve their
	// property order for native model rendering; JSON map marshaling would
	// alphabetize it before sp4rk's order-preserving provider sanitizer.
	if !changed {
		var wire bytes.Buffer
		if err := json.Compact(&wire, raw); err != nil {
			return nil, nil, contract.ErrInvalid
		}
		return schema, wire.Bytes(), nil
	}
	canonical, err := json.Marshal(value)
	return schema, canonical, err
}

// CompileToolSchema shares the bounded, local-only tool schema boundary with
// Planner. It never resolves references or fetches external schemas.
func CompileToolSchema(raw []byte) (*jsonschema.Schema, json.RawMessage, error) {
	return runnerSchema(raw)
}

// ParseToolJSON preserves duplicate-key and resource-limit validation before
// Planner or child tools decode their typed arguments.
func ParseToolJSON(raw []byte) (any, error) { return runnerJSON(raw) }
