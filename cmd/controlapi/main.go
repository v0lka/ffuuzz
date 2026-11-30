// Command controlapi generates the shared control API schema from Go wire types.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"ffuuzz/internal/api"
	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/curlexport"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/localmodel"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/settings"
)

type schema = map[string]any

type generator struct {
	definitions map[string]any
	names       map[reflect.Type]string
	enums       map[string][]string
}

// Struct tags describe actual JSON, including decimal-string replay seeds.
func (g *generator) describe(t reflect.Type) schema {
	if t == reflect.TypeOf(json.RawMessage{}) {
		return schema{}
	}
	if t == reflect.TypeOf(time.Time{}) {
		return schema{"type": "string", "format": "date-time"}
	}
	if t.Kind() == reflect.Pointer {
		return schema{"anyOf": []any{g.describe(t.Elem()), schema{"type": "null"}}}
	}
	if t.Name() != "" && t.PkgPath() != "" {
		name := g.names[t]
		if name == "" {
			name = t.Name()
			name = strings.ToUpper(name[:1]) + name[1:]
			for existing, used := range g.names {
				if used == name && existing != t {
					panic("wire schema name collision; provide an explicit name: " + t.String())
				}
			}
			g.names[t] = name
		}
		if _, ok := g.definitions[name]; !ok {
			g.definitions[name] = schema{}
			shape := g.shape(t)
			if enum := g.enums[t.PkgPath()+"."+t.Name()]; len(enum) > 0 {
				shape["enum"] = enum
			}
			g.definitions[name] = shape
		}
		return schema{"$ref": "#/components/schemas/" + name}
	}
	return g.shape(t)
}

func (g *generator) shape(t reflect.Type) schema {
	switch t.Kind() {
	case reflect.String:
		return schema{"type": "string"}
	case reflect.Bool:
		return schema{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return schema{"type": "integer"}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return schema{"type": "integer", "minimum": 0}
	case reflect.Float32, reflect.Float64:
		return schema{"type": "number"}
	case reflect.Interface:
		return schema{}
	case reflect.Slice:
		// encoding/json represents byte slices as base64 strings and nil slices as null.
		if t.Elem().Kind() == reflect.Uint8 {
			return schema{"type": []string{"string", "null"}, "contentEncoding": "base64"}
		}
		return schema{"anyOf": []any{schema{"type": "array", "items": g.describe(t.Elem())}, schema{"type": "null"}}}
	case reflect.Array:
		return schema{"type": "array", "items": g.describe(t.Elem()), "minItems": t.Len(), "maxItems": t.Len()}
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			panic("unsupported JSON map key: " + t.String())
		}
		return schema{"anyOf": []any{schema{"type": "object", "additionalProperties": g.describe(t.Elem())}, schema{"type": "null"}}}
	case reflect.Struct:
		properties := map[string]any{}
		required := []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			tags := strings.Split(f.Tag.Get("json"), ",")
			if tags[0] == "-" {
				continue
			}
			if f.Anonymous && tags[0] == "" {
				// encoding/json promotes untagged embedded fields into the parent.
				embedded := f.Type
				if embedded.Kind() == reflect.Pointer {
					embedded = embedded.Elem()
				}
				shape := g.shape(embedded)
				for key, value := range shape["properties"].(map[string]any) {
					if _, exists := properties[key]; exists {
						panic("ambiguous embedded JSON fields require an explicit wire view: " + t.String())
					}
					properties[key] = value
				}
				if f.Type.Kind() != reflect.Pointer {
					required = append(required, shape["required"].([]string)...)
				}
				continue
			}
			name := tags[0]
			if name == "" {
				name = f.Name
			}
			if _, exists := properties[name]; exists {
				panic("ambiguous JSON fields require an explicit wire view: " + t.String())
			}
			optional, asString := false, false
			for _, opt := range tags[1:] {
				if opt == "omitempty" || opt == "omitzero" {
					optional = true
				}
				if opt == "string" {
					asString = true
				}
			}
			value := g.describe(f.Type)
			if optional {
				// Omitted pointer, slice and map values do not serialize as JSON null.
				switch f.Type.Kind() {
				case reflect.Pointer:
					value = g.describe(f.Type.Elem())
				case reflect.Slice:
					if f.Type.Elem().Kind() != reflect.Uint8 {
						value = schema{"type": "array", "items": g.describe(f.Type.Elem())}
					}
				case reflect.Map:
					value = schema{"type": "object", "additionalProperties": g.describe(f.Type.Elem())}
				}
			} else {
				required = append(required, name)
			}
			if asString {
				value = schema{"type": "string", "pattern": "^-?[0-9]+$"}
			}
			properties[name] = value
		}
		sort.Strings(required)
		return schema{"type": "object", "properties": properties, "required": required, "additionalProperties": true}
	default:
		panic("unsupported JSON type: " + t.String())
	}
}

// Enumerations come from typed Go constants rather than another maintained list.
func readEnums(root string) (map[string][]string, error) {
	values := map[string][]string{}
	for _, pkg := range []string{"model", "operations", "settings", "config", "autopilot/contract"} {
		entries, err := os.ReadDir(filepath.Join(root, "internal", pkg))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal", pkg, entry.Name()), nil, 0)
			if err != nil {
				return nil, err
			}
			for _, decl := range f.Decls {
				d, ok := decl.(*ast.GenDecl)
				if !ok || d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					v := spec.(*ast.ValueSpec)
					typ, ok := v.Type.(*ast.Ident)
					if !ok {
						continue
					}
					for _, value := range v.Values {
						lit, ok := value.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						text, err := strconv.Unquote(lit.Value)
						if err != nil {
							return nil, err
						}
						key := "ffuuzz/internal/" + pkg + "." + typ.Name
						values[key] = append(values[key], text)
					}
				}
			}
		}
	}
	return values, nil
}

func generate(root string) ([]byte, error) {
	enums, err := readEnums(root)
	if err != nil {
		return nil, err
	}
	g := &generator{definitions: map[string]any{}, names: map[reflect.Type]string{}, enums: enums}
	roots := map[string]reflect.Type{
		"Campaign":               reflect.TypeOf(controlapi.CampaignView{}),
		"FindingOccurrence":      reflect.TypeOf(model.FindingOccurrence{}),
		"CampaignRun":            reflect.TypeOf(model.CampaignRun{}),
		"CampaignStats":          reflect.TypeOf(model.CampaignStats{}),
		"CaptureStatus":          reflect.TypeOf(model.CaptureStatus{}),
		"CampaignConfig":         reflect.TypeOf(model.CampaignConfig{}),
		"ReproductionArtifact":   reflect.TypeOf(model.ArtifactPayload{}),
		"Finding":                reflect.TypeOf(model.Finding{}),
		"RecordingSession":       reflect.TypeOf(model.RecordingSession{}),
		"ConfigResponse":         reflect.TypeOf(settings.View{}),
		"LocalModelStatus":       reflect.TypeOf(localmodel.Status{}),
		"LocalModelCatalogEntry": reflect.TypeOf(localmodel.Model{}),
		"LocalModelSetup":        reflect.TypeOf(localmodel.SetupRequest{}),
		"LocalModelArtifact":     reflect.TypeOf(localmodel.Artifact{}),
		"ConfigUpdate":           reflect.TypeOf(settings.Update{}),
		"RuntimeSettings":        reflect.TypeOf(settings.RuntimeView{}),
		"Operation":              reflect.TypeOf(operations.Operation{}),
		"APIError":               api.ControlErrorType(),
		"CurlExport":             reflect.TypeFor[curlexport.Export](),
		"FindingsExport":         reflect.TypeFor[findingreport.Export](),
		"GRPCCampaignPage":       reflect.TypeFor[operations.GRPCListView[model.GRPCCampaign]](),
		"GRPCRecordingPage":      reflect.TypeFor[operations.GRPCListView[operations.GRPCRecordingView]](),
		"GRPCFindingPage":        reflect.TypeFor[operations.GRPCListView[operations.GRPCFindingView]](),
	}
	for name, t := range roots {
		g.names[t] = name
	}
	for _, t := range roots {
		g.describe(t)
	}
	paths, err := g.paths(api.ControlWireContracts())
	if err != nil {
		return nil, err
	}
	document := schema{"openapi": "3.1.0", "info": schema{"title": "FFUUZZ control API contracts", "version": "1"},
		"servers": []any{schema{"url": "/api/v1"}}, "paths": paths,
		"security": []any{schema{}, schema{"bearerAuth": []string{}}},
		"components": schema{"schemas": g.definitions, "securitySchemes": schema{"bearerAuth": schema{
			"type": "http", "scheme": "bearer", "description": "Required for non-loopback access. Loopback requests may omit the token; Host and Origin checks still apply.",
		}}}}

	return json.MarshalIndent(document, "", "  ")
}

func main() {
	root := flag.String("root", ".", "project root")
	out := flag.String("out", "specs/contracts/control-api.openapi.json", "output path")
	check := flag.Bool("check", false, "fail if generated contract differs")
	flag.Parse()
	data, err := generate(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	data = append(data, '\n')
	if *check {
		saved, err := os.ReadFile(*out)
		if err != nil || string(saved) != string(data) {
			fmt.Fprintln(os.Stderr, "control API contract is stale; regenerate with go run ./cmd/controlapi")
			os.Exit(1)
		}
		return
	}
	if err := os.WriteFile(*out, data, 0644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
