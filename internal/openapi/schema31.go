package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type noSchemaIO struct{}

func (noSchemaIO) Load(string) (any, error) {
	return nil, fmt.Errorf("external schema loading is disabled")
}

// kin-openapi's typed SchemaRef cannot decode boolean schemas yet. Give its
// loader equivalent object schemas (true -> {}, false -> {not:{}}), retaining
// the original document separately for authoritative 2020-12 validation.
func sdkSchemaView(data []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var root any
	if err := d.Decode(&root); err != nil {
		return nil, err
	}
	// The SDK treats value:null as an absent Example value. Keep those literals
	// in the original document; omit their SDK copies until request validation.
	type nullExample struct {
		owner map[string]any
		name  string
	}
	var nullExamples []nullExample
	var exampleErr error
	rawRoot, _ := root.(map[string]any)
	var schema func(any) any
	schema = func(v any) any {
		if b, ok := v.(bool); ok {
			if b {
				return map[string]any{}
			}
			return map[string]any{"not": map[string]any{}}
		}
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		for k, child := range m {
			switch k {
			case "properties", "patternProperties", "dependentSchemas", "$defs":
				if props, ok := child.(map[string]any); ok {
					for name, sub := range props {
						props[name] = schema(sub)
					}
				}
			case "allOf", "anyOf", "oneOf", "prefixItems":
				if list, ok := child.([]any); ok {
					for i, sub := range list {
						list[i] = schema(sub)
					}
				}
			case "items", "contains", "not", "if", "then", "else", "additionalProperties", "unevaluatedProperties", "propertyNames", "unevaluatedItems":
				m[k] = schema(child)
			}
		}
		return m
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if k == "schema" {
					x[k] = schema(child)
					continue
				}
				if k == "schemas" {
					if schemas, ok := child.(map[string]any); ok {
						for name, s := range schemas {
							schemas[name] = schema(s)
						}
					}
					continue
				}
				if k == "examples" {
					if examples, ok := child.(map[string]any); ok {
						for name, ref := range examples {
							example, _ := resolveRaw(rawRoot, ref).(map[string]any)
							value, present := example["value"]
							_, external := example["externalValue"]
							if present && external {
								exampleErr = fmt.Errorf("example value and externalValue are mutually exclusive")
							}
							if present && value == nil && !external {
								nullExamples = append(nullExamples, nullExample{examples, name})
							}
						}
					}
					continue
				}
				if k != "example" && k != "examples" && k != "default" && k != "const" && k != "enum" {
					walk(child)
				}
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(root)
	if exampleErr != nil {
		return nil, exampleErr
	}
	// Defer removal so local references remain resolvable during traversal.
	for _, example := range nullExamples {
		delete(example.owner, example.name)
	}
	return json.Marshal(root)
}

func rawDocument(parsed ParseResult) (map[string]any, error) {
	if parsed.rawRoot != nil {
		return parsed.rawRoot, nil
	}
	d := json.NewDecoder(bytes.NewReader(parsed.normalized))
	d.UseNumber()
	var root map[string]any
	if err := d.Decode(&root); err != nil {
		return nil, err
	}
	return root, nil
}

func rawPointer(root map[string]any, ref string) any {
	var next any = root
	for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		key := strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch x := next.(type) {
		case map[string]any:
			next = x[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			next = x[i]
		default:
			return nil
		}
	}
	return next
}

func resolveRaw(root map[string]any, v any) any {
	for i := 0; i < 64; i++ {
		obj, ok := v.(map[string]any)
		if !ok {
			return v
		}
		ref, ok := obj["$ref"].(string)
		if !ok {
			return v
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil
		}
		next := rawPointer(root, ref)
		if next == nil {
			return nil
		}
		// Preserve 3.1 siblings of $ref instead of silently replacing them.
		if len(obj) > 1 {
			if target, ok := next.(map[string]any); ok {
				merged := maps.Clone(target)
				for k, value := range obj {
					if k != "$ref" {
						merged[k] = value
					}
				}
				next = merged
			}
		}
		v = next
	}
	return nil
}

func rawChild(root map[string]any, v any, key string) any {
	obj, _ := resolveRaw(root, v).(map[string]any)
	return obj[key]
}

func operationRaw(parsed ParseResult) (map[string]any, any, any) {
	root, err := rawDocument(parsed)
	if err != nil {
		return nil, nil, nil
	}
	path := rawChild(root, rawChild(root, root, "paths"), parsed.operationPath)
	op := rawChild(root, path, parsed.operationMethod)
	return root, path, op
}

func bodyRawSchema(parsed ParseResult, contentType string) any {
	root, _, op := operationRaw(parsed)
	return rawChild(root, rawChild(root, rawChild(root, rawChild(root, op, "requestBody"), "content"), contentType), "schema")
}

func parameterRaw(parsed ParseResult, p *openapi3.Parameter) map[string]any {
	root, path, op := operationRaw(parsed)
	var selected map[string]any
	for _, owner := range []any{path, op} {
		params, _ := rawChild(root, owner, "parameters").([]any)
		for _, param := range params {
			obj, _ := resolveRaw(root, param).(map[string]any)
			if obj["name"] == p.Name && obj["in"] == p.In {
				selected = obj
			}
		}
	}
	return selected
}

func parameterRawSchema(parsed ParseResult, p *openapi3.Parameter) any {
	root, _, _ := operationRaw(parsed)
	obj := parameterRaw(parsed, p)
	if schema, exists := obj["schema"]; exists {
		return schema
	}
	for _, ct := range sortedAnyKeysFrom(obj["content"]) {
		return rawChild(root, rawChild(root, obj["content"], ct), "schema")
	}
	return nil
}

// Preserve literal null and exact JSON numbers in examples, including local refs.
func literalExample(parsed ParseResult, object map[string]any) (any, bool) {
	if value, exists := object["example"]; exists {
		return value, true
	}
	root, _, _ := operationRaw(parsed)
	for _, name := range sortedAnyKeysFrom(object["examples"]) {
		example, _ := resolveRaw(root, rawChild(root, object["examples"], name)).(map[string]any)
		if value, exists := example["value"]; exists {
			return value, true
		}
	}
	return nil, false
}

func sortedAnyKeysFrom(v any) []string { m, _ := v.(map[string]any); return sortedAnyKeys(m) }

// Validate the original 2020-12 schema, including const:null, boolean schemas
// and keywords which a typed Go schema might otherwise omit while marshaling.
// Compile failures are errors; there is no fallback to weaker 3.0 validation.
func validateSeed(parsed ParseResult, schema *openapi3.Schema, value any, raw any) error {
	if !strings.HasPrefix(parsed.SourceVersion, "3.1.") {
		return schema.VisitJSON(value, openapi3.VisitAsRequest())
	}
	// Keep navigation data read-only. Request-specific readOnly handling and
	// injected schema locations belong to a private validation document.
	copyParsed := parsed
	copyParsed.rawRoot = nil
	root, err := rawDocument(copyParsed)
	if err != nil {
		return err
	}
	rawEncoded, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(rawEncoded))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if raw == nil {
		return fmt.Errorf("original OpenAPI 3.1 schema is unavailable")
	}
	key := "x-ffuuzz-seed-schema"
	for root[key] != nil {
		key += "_"
	}
	root[key] = raw
	// readOnly required properties are response-only in an OpenAPI request.
	var prepare func(any, int) error
	prepare = func(v any, depth int) error {
		if depth > 64 {
			return fmt.Errorf("schema validation depth exceeded")
		}
		switch x := v.(type) {
		case map[string]any:
			if dialect, ok := x["$schema"].(string); ok && dialect == "https://spec.openapis.org/oas/3.1/dialect/base" {
				x["$schema"] = "https://json-schema.org/draft/2020-12/schema"
			}
			if props, ok := x["properties"].(map[string]any); ok {
				if required, ok := x["required"].([]any); ok {
					kept := make([]any, 0, len(required))
					for _, name := range required {
						s, _ := resolveRaw(root, props[fmt.Sprint(name)]).(map[string]any)
						if s["readOnly"] != true {
							kept = append(kept, name)
						}
					}
					x["required"] = kept
				}
			}
			for k, child := range x {
				if k == "example" || k == "examples" || k == "default" || k == "enum" || k == "const" {
					continue
				}
				if err := prepare(child, depth+1); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range x {
				if err := prepare(child, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := prepare(root, 0); err != nil {
		return err
	}
	if parsed.ctx != nil {
		if err := parsed.ctx.Err(); err != nil {
			return err
		}
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(noSchemaIO{})
	const base = "https://ffuuzz.invalid/import/openapi.json"
	if err := c.AddResource(base, root); err != nil {
		return err
	}
	compiled, err := c.Compile(base + "#/" + key)
	if err != nil {
		return fmt.Errorf("compile request schema: %w", err)
	}
	return compiled.Validate(value)
}

// Preserve exact seed literals; each source version keeps its own keyword set.
func originalSeed(parsed ParseResult, raw any, generated any) any {
	root, err := rawDocument(parsed)
	if err != nil {
		return generated
	}
	keywords := []string{"example", "default", "enum"}
	schema31 := strings.HasPrefix(parsed.SourceVersion, "3.1.")
	if schema31 {
		keywords = []string{"example", "examples", "const", "default", "enum"}
	}
	var overlay func(any, any, int) any
	overlay = func(raw, value any, depth int) any {
		if depth > 8 {
			return value
		}
		s, _ := resolveRaw(root, raw).(map[string]any)
		if s == nil {
			return value
		}
		for _, k := range keywords {
			if v, exists := s[k]; exists {
				if k == "examples" || k == "enum" {
					if list, ok := v.([]any); ok && len(list) > 0 {
						return list[0]
					}
				} else {
					return v
				}
			}
		}
		// Seed generation selects the first alternative before walking properties.
		for _, key := range []string{"oneOf", "anyOf"} {
			if choices, ok := s[key].([]any); ok && len(choices) > 0 {
				return overlay(choices[0], value, depth+1)
			}
		}
		switch v := value.(type) {
		case map[string]any:
			props, _ := s["properties"].(map[string]any)
			for name, child := range v {
				v[name] = overlay(props[name], child, depth+1)
			}
			// allOf objects are merged in the same order as the generated seed.
			branches, _ := s["allOf"].([]any)
			for _, branch := range branches {
				if extra, ok := overlay(branch, maps.Clone(v), depth+1).(map[string]any); ok {
					maps.Copy(v, extra)
				}
			}
		case []any:
			var prefix []any
			if schema31 {
				prefix, _ = s["prefixItems"].([]any)
			}
			for i, child := range v {
				item := s["items"]
				if i < len(prefix) {
					item = prefix[i]
				}
				v[i] = overlay(item, child, depth+1)
			}
		}
		return value
	}
	return overlay(raw, generated, 0)
}
