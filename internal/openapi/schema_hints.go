package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"

	"ffuuzz/internal/model"
)

func collectBodyHints(schema *openapi3.Schema, location, pointer string, out *[]model.ParameterHint, value any) {
	collectBodyHintsBounded(schema, location, pointer, out, value, make(map[*openapi3.Schema]bool), 0)
}

func collectBodyHintsBounded(schema *openapi3.Schema, location, pointer string, out *[]model.ParameterHint, value any, visiting map[*openapi3.Schema]bool, depth int) {
	if schema == nil || visiting[schema] || depth > 8 || len(*out) >= 4096 {
		return
	}
	visiting[schema] = true
	defer delete(visiting, schema)
	if schemaType(schema) != openapi3.TypeObject || len(schema.Properties) == 0 {
		name := "body"
		if pointer != "" {
			parts := strings.Split(pointer, "/")
			name = parts[len(parts)-1]
		}
		*out = append(*out, hintFromSchema(name, location, pointer, schema, true, scalarString(value)))
		return
	}
	obj, _ := value.(map[string]any)
	keys := slices.Sorted(maps.Keys(schema.Properties))
	for _, key := range keys {
		if len(*out) >= 4096 {
			return
		}
		ref := schema.Properties[key]
		if ref == nil || ref.Value == nil || ref.Value.ReadOnly {
			continue
		}
		childPointer := pointer + "/" + escapeJSONPointer(key)
		childValue := any(nil)
		if obj != nil {
			childValue = obj[key]
		}
		if schemaType(ref.Value) == openapi3.TypeObject && len(ref.Value.Properties) > 0 && location == "body" {
			collectBodyHintsBounded(ref.Value, location, childPointer, out, childValue, visiting, depth+1)
			continue
		}
		h := hintFromSchema(key, location, childPointer, ref.Value, contains(schema.Required, key), scalarString(childValue))
		*out = append(*out, h)
	}
}

func hintFromSchema(name, location, pointer string, schema *openapi3.Schema, required bool, original string) model.ParameterHint {
	h := model.ParameterHint{Name: name, Location: location, JSONPointer: pointer, Required: required, OriginalValue: original}
	if schema == nil {
		return h
	}
	h.Type = schemaType(schema)
	h.Format = schema.Format
	h.Minimum = cloneFloat(schema.Min)
	h.Maximum = cloneFloat(schema.Max)
	if schema.MinLength > 0 {
		v := schema.MinLength
		h.MinLength = &v
	}
	if schema.MaxLength != nil {
		v := *schema.MaxLength
		h.MaxLength = &v
	}
	for _, v := range schema.Enum {
		h.Enum = append(h.Enum, scalarString(v))
	}
	return h
}

func escapeJSONPointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}

// Keep schema and example traversal stable across map iteration orders.
func sortedAnyKeys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

// Bound complete metadata as well as request bytes before expanding schema hints.
func validateHintSchema(schema *openapi3.Schema, visiting map[*openapi3.Schema]bool, depth int, nodes *int) error {
	if schema == nil || visiting[schema] {
		return nil
	}
	*nodes++
	if depth > 8 || *nodes > 4096 {
		return fmt.Errorf("schema hint expansion exceeds depth/value budget")
	}
	if len(schema.Enum) > 256 {
		return fmt.Errorf("schema enum exceeds 256 hint values")
	}
	encoded, err := json.Marshal(schema.Enum)
	if err != nil || len(encoded) > 64<<10 {
		return fmt.Errorf("schema enum metadata exceeds 64 KiB")
	}
	visiting[schema] = true
	defer delete(visiting, schema)
	for _, ref := range schema.Properties {
		if ref != nil {
			if err := validateHintSchema(ref.Value, visiting, depth+1, nodes); err != nil {
				return err
			}
		}
	}
	for _, refs := range []openapi3.SchemaRefs{schema.AllOf, schema.OneOf, schema.AnyOf, schema.PrefixItems} {
		for _, ref := range refs {
			if ref != nil {
				if err := validateHintSchema(ref.Value, visiting, depth+1, nodes); err != nil {
					return err
				}
			}
		}
	}
	if schema.Items != nil {
		return validateHintSchema(schema.Items.Value, visiting, depth+1, nodes)
	}
	return nil
}
