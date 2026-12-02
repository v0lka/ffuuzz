package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

type seedBudget struct{ nodes, bytes int }

func seedValue(schema *openapi3.Schema, visiting map[*openapi3.Schema]bool, depth int, response bool) (any, error) {
	return seedValueBounded(schema, visiting, depth, response, &seedBudget{nodes: 4096, bytes: 2 << 20})
}

func seedValueBounded(schema *openapi3.Schema, visiting map[*openapi3.Schema]bool, depth int, response bool, budget *seedBudget) (any, error) {
	budget.nodes--
	if budget.nodes < 0 {
		return nil, fmt.Errorf("schema seed exceeds 4096 values")
	}
	if schema == nil {
		return nil, nil
	}
	if depth > 8 || visiting[schema] {
		return nil, fmt.Errorf("recursive or deeply nested schema requires an explicit example")
	}
	// Mark before following composition branches: anyOf/oneOf may recurse.
	visiting[schema] = true
	defer delete(visiting, schema)
	selected := schema.Example
	if selected == nil && len(schema.Examples) > 0 {
		selected = schema.Examples[0]
	}
	if selected == nil && schema.Const != nil {
		selected = schema.Const
	}
	if selected == nil {
		if examples, ok := schema.Extensions["examples"].([]any); ok && len(examples) > 0 {
			selected = examples[0]
		}
	}
	if selected == nil {
		selected = schema.Extensions["const"]
	}
	if selected == nil {
		selected = schema.Default
	}
	if selected == nil && len(schema.Enum) > 0 {
		selected = schema.Enum[0]
	}
	if selected != nil {
		encoded, err := json.Marshal(selected)
		if err != nil {
			return nil, err
		}
		budget.bytes -= len(encoded)
		if budget.bytes < 0 {
			return nil, fmt.Errorf("schema seed exceeds 2 MiB")
		}
		return selected, nil
	}
	for _, choices := range []openapi3.SchemaRefs{schema.OneOf, schema.AnyOf} {
		if len(choices) > 0 && choices[0] != nil {
			return seedValueBounded(choices[0].Value, visiting, depth+1, response, budget)
		}
	}
	typ := schemaType(schema)
	if typ == "" && len(schema.Properties) > 0 {
		typ = openapi3.TypeObject
	}
	switch typ {
	case openapi3.TypeObject:
		obj := make(map[string]any)
		keys := slices.Sorted(maps.Keys(schema.Properties))
		for _, k := range keys {
			ref := schema.Properties[k]
			if ref == nil || ref.Value == nil || response && ref.Value.WriteOnly || !response && ref.Value.ReadOnly {
				continue
			}
			if visiting[ref.Value] && !contains(schema.Required, k) {
				continue
			}
			budget.bytes -= len(k) + 4
			if budget.bytes < 0 {
				return nil, fmt.Errorf("schema seed exceeds 2 MiB")
			}
			value, err := seedValueBounded(ref.Value, visiting, depth+1, response, budget)
			if err != nil {
				return nil, err
			}
			obj[k] = value
		}
		for _, ref := range schema.AllOf {
			if ref == nil || ref.Value == nil {
				continue
			}
			value, err := seedValueBounded(ref.Value, visiting, depth+1, response, budget)
			if err != nil {
				return nil, err
			}
			if extra, ok := value.(map[string]any); ok {
				for k, v := range extra {
					obj[k] = v
				}
			}
		}
		return obj, nil
	case openapi3.TypeArray:
		if (schema.Items == nil || schema.Items.Value == nil) && len(schema.PrefixItems) == 0 {
			return []any{}, nil
		}
		count := schema.MinItems
		if count < 1 {
			count = 1
		}
		if count < uint64(len(schema.PrefixItems)) {
			count = uint64(len(schema.PrefixItems))
		}
		if schema.MaxItems != nil && count > *schema.MaxItems {
			count = *schema.MaxItems
		}
		if count > maxSeedItems {
			return nil, fmt.Errorf("array minimum exceeds 1024 seed items")
		}
		items := make([]any, 0, int(count))
		for i := uint64(0); i < count; i++ {
			var child *openapi3.Schema
			if int(i) < len(schema.PrefixItems) {
				if schema.PrefixItems[i] != nil {
					child = schema.PrefixItems[i].Value
				}
			} else if schema.Items != nil {
				child = schema.Items.Value
			}
			value, err := seedValueBounded(child, visiting, depth+1, response, budget)
			if err != nil {
				return nil, err
			}
			items = append(items, value)
		}
		return items, nil
	case openapi3.TypeInteger, openapi3.TypeNumber:
		// Work on a private schema copy: 3.1 numeric exclusive bounds may be
		// tighter than inclusive bounds, and must not mutate the parsed document.
		copySchema := *schema
		schema = &copySchema
		if v := schema.ExclusiveMin.Value; v != nil && (schema.Min == nil || *v >= *schema.Min) {
			schema.Min = cloneFloat(v)
			schema.ExclusiveMin = openapi3.ExclusiveBound{Bool: new(true)}
		}
		if v := schema.ExclusiveMax.Value; v != nil && (schema.Max == nil || *v <= *schema.Max) {
			schema.Max = cloneFloat(v)
			schema.ExclusiveMax = openapi3.ExclusiveBound{Bool: new(true)}
		}
		value := 0.0
		if schema.Min != nil {
			value = *schema.Min
			if schema.ExclusiveMin.IsTrue() {
				value = math.Nextafter(value, math.Inf(1))
			}
		}
		if typ == openapi3.TypeInteger {
			value = math.Ceil(value)
		}
		if schema.MultipleOf != nil && *schema.MultipleOf > 0 {
			value = math.Ceil(value / *schema.MultipleOf) * *schema.MultipleOf
		}
		if schema.Max != nil && (value > *schema.Max || schema.ExclusiveMax.IsTrue() && value >= *schema.Max) {
			value = *schema.Max
			if schema.ExclusiveMax.IsTrue() {
				value = math.Nextafter(value, math.Inf(-1))
			}
			if typ == openapi3.TypeInteger {
				value = math.Floor(value)
			}
			if schema.MultipleOf != nil && *schema.MultipleOf > 0 {
				value = math.Floor(value / *schema.MultipleOf) * *schema.MultipleOf
			}
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("nonfinite numeric seed")
		}
		if typ == openapi3.TypeInteger {
			return json.Number(strconv.FormatFloat(value, 'f', 0, 64)), nil
		}
		return value, nil
	case openapi3.TypeBoolean:
		return true, nil
	case openapi3.TypeNull:
		return nil, nil
	case openapi3.TypeString:
		value := ""
		switch schema.Format {
		case "email":
			value = "user@example.com"
		case "uuid":
			value = "00000000-0000-4000-8000-000000000000"
		case "date":
			value = "2026-01-01"
		case "date-time":
			value = "2026-01-01T00:00:00Z"
		case "uri", "url":
			value = "https://example.invalid/"
		}
		length := schema.MinLength
		if length < 1 {
			length = 1
		}
		if schema.MaxLength != nil && length > *schema.MaxLength {
			length = *schema.MaxLength
		}
		if schema.MinLength > maxSeedStringLen || length > uint64(max(budget.bytes, 0)) {
			return nil, fmt.Errorf("string seed exceeds size budget")
		}
		if value == "" {
			value = strings.Repeat("a", int(length))
		}
		budget.bytes -= len(value) + 2
		if budget.bytes < 0 {
			return nil, fmt.Errorf("schema seed exceeds 2 MiB")
		}
		return value, nil
	default:
		return "value", nil
	}
}

func schemaType(schema *openapi3.Schema) string {
	if schema == nil {
		return ""
	}
	for _, typ := range []string{openapi3.TypeObject, openapi3.TypeArray, openapi3.TypeInteger, openapi3.TypeNumber, openapi3.TypeBoolean, openapi3.TypeString} {
		if schema.Type != nil && schema.Type.Includes(typ) {
			return typ
		}
	}
	if len(schema.Properties) > 0 {
		return openapi3.TypeObject
	}
	if schema.Items != nil {
		return openapi3.TypeArray
	}
	if len(schema.PrefixItems) > 0 {
		return openapi3.TypeArray
	}
	for _, ref := range schema.AllOf {
		if ref != nil && ref.Value != nil && ref.Value != schema && (len(ref.Value.Properties) > 0 || ref.Value.Type != nil && ref.Value.Type.Includes(openapi3.TypeObject)) {
			return openapi3.TypeObject
		}
	}
	if schema.Type != nil && schema.Type.Includes(openapi3.TypeNull) {
		return openapi3.TypeNull
	}
	return openapi3.TypeString
}

func scalarString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(b)
	}
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func cloneFloat(v *float64) *float64 {
	if v == nil {
		return nil
	}
	copy := *v
	return &copy
}
