package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"ffuuzz/internal/model"
	"gopkg.in/yaml.v3"
)

var importSlots = make(chan struct{}, 2)

// Synchronous library stages retain their permit until they really finish.
// Cancellation never spawns abandoned parser goroutines. Input/graph limits
// bound stages which do not themselves observe a Go context.
func importBudget(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	select {
	case importSlots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-importSlots
			cancel()
			return nil, nil, err
		}
		return ctx, func() { <-importSlots; cancel() }, nil
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	}
}

func Parse(data []byte) (ParseResult, error) { return ParseContext(context.Background(), data) }
func ParseContext(ctx context.Context, data []byte) (ParseResult, error) {
	ctx, release, err := importBudget(ctx)
	if err != nil {
		return ParseResult{}, err
	}
	defer release()
	return parse(ctx, data)
}

func GenerateSeeds(parsed ParseResult, raw []byte, opts Options) ([]model.RecordingSession, error) {
	return GenerateSeedsContext(context.Background(), parsed, raw, opts)
}
func GenerateSeedsContext(ctx context.Context, parsed ParseResult, raw []byte, opts Options) ([]model.RecordingSession, error) {
	ctx, release, err := importBudget(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return generateSeeds(ctx, parsed, raw, opts)
}

// ImportContext shares one permit and one deadline across parsing and generation.
func ImportContext(ctx context.Context, data []byte, opts Options) ([]model.RecordingSession, string, error) {
	ctx, release, err := importBudget(ctx)
	if err != nil {
		return nil, "", err
	}
	defer release()
	parsed, err := parse(ctx, data)
	if err != nil {
		return nil, "", err
	}
	rows, err := generateSeeds(ctx, parsed, data, opts)
	if err != nil {
		return nil, "", err
	}
	return rows, parsed.SourceVersion, nil
}

// Decode YAML into a bounded JSON-compatible tree before invoking the SDK.
// Aliases are expanded with a shared node budget; cycles and duplicate keys are
// rejected. External references and unknown schema dialects never trigger I/O.
func normalizeDocument(ctx context.Context, data []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	var root, extra yaml.Node
	if err := d.Decode(&root); err != nil {
		return nil, fmt.Errorf("invalid YAML/JSON document: %w", err)
	}
	if err := d.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("exactly one OpenAPI document is required")
	}
	nodes, expandedBytes := 0, 0
	stack := map[*yaml.Node]bool{}
	var convert func(*yaml.Node, int, bool, string) (any, error)
	convert = func(n *yaml.Node, depth int, payload bool, container string) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		nodes++
		expandedBytes += 2
		if nodes > 50000 || depth > 64 || expandedBytes > 10<<20 {
			return nil, fmt.Errorf("OpenAPI exceeds node/depth budget")
		}
		if stack[n] {
			return nil, fmt.Errorf("cyclic YAML alias")
		}
		stack[n] = true
		defer delete(stack, n)
		switch n.Kind {
		case yaml.DocumentNode:
			if len(n.Content) != 1 {
				return nil, fmt.Errorf("empty document")
			}
			return convert(n.Content[0], depth, payload, container)
		case yaml.AliasNode:
			return convert(n.Alias, depth+1, payload, container)
		case yaml.MappingNode:
			obj := map[string]any{}
			for i := 0; i < len(n.Content); i += 2 {
				key := n.Content[i]
				if key.Kind != yaml.ScalarNode || key.Value == "<<" {
					return nil, fmt.Errorf("non-scalar or YAML merge keys are unsupported")
				}
				if _, exists := obj[key.Value]; exists {
					return nil, fmt.Errorf("duplicate OpenAPI object key")
				}
				expandedBytes += len(key.Value) + 4
				childContainer := key.Value
				if namedMap(container) {
					childContainer = ""
				}
				v, err := convert(n.Content[i+1], depth+1, payload || literalField(container, key.Value), childContainer)
				if err != nil {
					return nil, err
				}
				if !payload && (key.Value == "$ref" || key.Value == "$dynamicRef") {
					ref, ok := v.(string)
					if !ok || !strings.HasPrefix(ref, "#") {
						return nil, fmt.Errorf("only local OpenAPI references are allowed")
					}
				}
				if !payload && (key.Value == "$schema" || key.Value == "jsonSchemaDialect") {
					if v != "https://json-schema.org/draft/2020-12/schema" && v != "https://spec.openapis.org/oas/3.1/dialect/base" {
						return nil, fmt.Errorf("unsupported JSON Schema dialect")
					}
				}
				obj[key.Value] = v
			}
			return obj, nil
		case yaml.SequenceNode:
			out := make([]any, 0, len(n.Content))
			for _, child := range n.Content {
				v, err := convert(child, depth+1, payload, "")
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
			return out, nil
		case yaml.ScalarNode:
			// JSON numbers must survive normalization without float64 rounding.
			if (n.Tag == "!!int" || n.Tag == "!!float") && json.Valid([]byte(n.Value)) {
				expandedBytes += len(n.Value)
				if expandedBytes > 10<<20 {
					return nil, fmt.Errorf("expanded OpenAPI exceeds 10 MiB")
				}
				return json.Number(n.Value), nil
			}
			var value any
			if err := n.Decode(&value); err != nil {
				return nil, err
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			expandedBytes += len(encoded)
			if expandedBytes > 10<<20 {
				return nil, fmt.Errorf("expanded OpenAPI exceeds 10 MiB")
			}
			return value, nil
		default:
			return nil, fmt.Errorf("unsupported YAML value")
		}
	}
	v, err := convert(&root, 0, false, "")
	if err != nil {
		return nil, err
	}
	if err := referenceBudget(ctx, v); err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(out) > 10<<20 {
		return nil, fmt.Errorf("normalized OpenAPI exceeds 10 MiB")
	}
	return out, ctx.Err()
}

func namedMap(container string) bool {
	switch container {
	case "properties", "patternProperties", "$defs", "dependentSchemas", "schemas", "definitions", "parameters", "requestBodies", "responses", "headers", "content", "encoding", "paths", "webhooks", "callbacks", "links", "variables":
		return true
	}
	return false
}

func literalField(container, key string) bool {
	if namedMap(container) {
		return false
	}
	return key == "example" || key == "examples" || key == "default" || key == "enum" || key == "const"
}

// A compact DAG of repeated local references can expand exponentially inside
// schema validators. Estimate expanded work before passing it to the SDK.
// Back-edges are allowed for recursive schemas; seed generation has its own
// recursion bound and requires an explicit example when necessary.
func referenceBudget(ctx context.Context, document any) error {
	root, _ := document.(map[string]any)
	memo, active := map[string]int{}, map[string]bool{}
	const maxWork = 100000
	var visit func(any, int, bool, string) (int, error)
	visit = func(v any, depth int, payload bool, container string) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if depth > 128 {
			return 0, fmt.Errorf("OpenAPI reference depth exceeds budget")
		}
		cost := 1
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if !payload && (k == "$ref" || k == "$dynamicRef") {
					ref, _ := child.(string)
					if !strings.HasPrefix(ref, "#/") || active[ref] {
						continue
					}
					n, exists := memo[ref]
					if !exists {
						target := rawPointer(root, ref)
						active[ref] = true
						var err error
						n, err = visit(target, depth+1, false, "")
						delete(active, ref)
						if err != nil {
							return 0, err
						}
						memo[ref] = n
					}
					cost += n
				} else {
					childContainer := k
					if namedMap(container) {
						childContainer = ""
					}
					n, err := visit(child, depth+1, payload || literalField(container, k), childContainer)
					if err != nil {
						return 0, err
					}
					cost += n
				}
				if cost > maxWork {
					return 0, fmt.Errorf("OpenAPI expanded reference graph exceeds budget")
				}
			}
		case []any:
			for _, child := range x {
				n, err := visit(child, depth+1, payload, "")
				if err != nil {
					return 0, err
				}
				cost += n
				if cost > maxWork {
					return 0, fmt.Errorf("OpenAPI expanded reference graph exceeds budget")
				}
			}
		}
		return cost, nil
	}
	_, err := visit(document, 0, false, "")
	return err
}
