package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ffuuzz/internal/api"
)

var pathField = regexp.MustCompile(`\{([^{}]+)\}`)

// Output presence follows encoding/json; input presence follows decoding and
// binding tags. Business rules still run in application services after decoding.
func (g *generator) input(t reflect.Type) schema {
	if t == reflect.TypeFor[json.RawMessage]() || t == reflect.TypeFor[time.Time]() {
		return g.describe(t)
	}
	if t.Kind() == reflect.Pointer {
		return schema{"anyOf": []any{g.input(t.Elem()), schema{"type": "null"}}}
	}
	switch t.Kind() {
	case reflect.Struct:
		g.describe(t)
		name := g.names[t] + "RequestShape"
		ref := schema{"$ref": "#/components/schemas/" + name}
		if _, exists := g.definitions[name]; exists {
			return ref
		}
		g.definitions[name] = schema{}
		properties, required := schema{}, []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			parts := strings.Split(f.Tag.Get("json"), ",")
			if parts[0] == "-" {
				continue
			}
			if f.Anonymous && parts[0] == "" {
				panic("request embedding requires an explicit wire view: " + t.String())
			}
			key := parts[0]
			if key == "" {
				key = f.Name
			}
			value := g.input(f.Type)
			if strings.Contains(","+f.Tag.Get("json")+",", ",string,") {
				value = schema{"type": "string", "pattern": "^-?[0-9]+$"}
			}
			properties[key] = value
			if strings.Contains(","+f.Tag.Get("binding")+",", ",required,") {
				required = append(required, key)
			}
		}
		g.definitions[name] = schema{"type": "object", "properties": properties, "required": required, "additionalProperties": true}
		return ref
	case reflect.Slice:
		if t.Elem().Kind() != reflect.Uint8 {
			return schema{"anyOf": []any{schema{"type": "array", "items": g.input(t.Elem())}, schema{"type": "null"}}}
		}
	case reflect.Map:
		return schema{"anyOf": []any{schema{"type": "object", "additionalProperties": g.input(t.Elem())}, schema{"type": "null"}}}
	}
	return g.describe(t)
}

// Every route has typed JSON success or an explicit bodyless/stream/download response.
func (g *generator) paths(contracts []api.WireContract) (schema, error) {
	paths := schema{}
	for _, c := range contracts {
		methods, exists := paths[c.Path].(schema)
		if !exists {
			methods = schema{}
			paths[c.Path] = methods
		}
		method := strings.ToLower(c.Method)
		if _, duplicate := methods[method]; duplicate {
			return nil, fmt.Errorf("duplicate wire contract: %s %s", c.Method, c.Path)
		}
		parameters := []any{}
		for _, match := range pathField.FindAllStringSubmatch(c.Path, -1) {
			value := schema{"type": "string", "format": "uuid"}
			if match[1] == "key" {
				value = schema{"type": "string", "pattern": "^[a-fA-F0-9]{64}$"}
			}
			parameters = append(parameters, schema{"name": match[1], "in": "path", "required": true, "schema": value})
		}
		if c.Page {
			parameters = append(parameters,
				schema{"name": "limit", "in": "query", "schema": schema{"type": "integer", "minimum": 1, "maximum": 50}},
				schema{"name": "offset", "in": "query", "schema": schema{"type": "integer", "minimum": 0, "maximum": 1000000}})
		}
		for _, name := range c.Queries {
			value := schema{"type": "string"}
			switch name {
			case "run_id":
				value["format"] = "uuid"
			case "include_entries", "raw":
				value["enum"] = []string{"true", "false"}
			case "purpose":
				value["enum"] = []string{"chat", "embeddings"}
			case "scheme":
				value["enum"] = []string{"http", "https"}
			case "port":
				value["type"] = "integer"
				value["minimum"], value["maximum"] = 1, 65535
			case "max_body_bytes", "exchange_index":
				value["type"] = "integer"
			case "after":
				value["type"], value["minimum"] = "integer", 0
			}
			parameters = append(parameters, schema{"name": name, "in": "query", "schema": value, "required": requiredQuery(c, name)})
		}
		if c.Idempotency || c.BatchKey || c.CommandKey {
			key := schema{"type": "string", "minLength": 1, "maxLength": 128}
			if c.BatchKey {
				key["minLength"], key["pattern"] = 8, "^[A-Za-z0-9_.:-]{8,128}$"
			}
			if c.CommandKey {
				key = schema{"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}
			}
			parameters = append(parameters, schema{"name": "Idempotency-Key", "in": "header", "required": true, "schema": key})
		}
		if c.CursorReplay {
			parameters = append(parameters, schema{"name": "Last-Event-ID", "in": "header", "required": false, "schema": schema{"type": "string", "pattern": "^(0|[1-9][0-9]*)$"},
				"description": "Replay cursor; when after is also supplied both cursors must agree. Expired or impossible cursors receive a reset snapshot."})
		}
		op := schema{"parameters": parameters, "responses": schema{},
			"operationId": strings.ToLower(c.Method) + strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_").Replace(c.Path)}
		if c.Request != nil || c.UploadOption != "" {
			media := "application/json"
			var shape schema
			if c.Request != nil {
				shape = g.input(c.Request)
			} else {
				media = "multipart/form-data"
				shape = schema{"type": "object", "required": []string{"file"}, "additionalProperties": false,
					"properties": schema{"file": schema{"type": "string", "format": "binary", "x-max-bytes": 10 << 20},
						c.UploadOption: schema{"type": "string", "x-max-bytes": 16 << 10}}}
			}
			op["requestBody"] = schema{"required": !c.RequestOptional, "x-max-bytes": c.RequestLimit,
				"description": "Structural JSON shape; application validation also checks values and current state.",
				"content":     schema{media: schema{"schema": shape}}}
		}
		responses := op["responses"].(schema)
		for status, value := range c.Responses {
			response := schema{"description": "Successful response"}
			if value != nil {
				response["content"] = schema{"application/json": schema{"schema": g.describe(value)}}
				if value == reflect.TypeFor[json.RawMessage]() {
					response["description"] = "Original stored artifact bytes, served unchanged. Historical payloads can be incomplete; consumers must validate before use. ReproductionArtifact describes the current generated format."
				}
			}
			if c.Download {
				content := response["content"].(schema)
				for _, media := range []string{"text/csv", "text/markdown", "text/html", "application/pdf"} {
					content[media] = schema{"schema": schema{"type": "string", "format": "binary"}}
				}
				response["headers"] = schema{"Content-Disposition": schema{"schema": schema{"type": "string"}}}
			}
			if c.Events != nil {
				response["content"] = schema{"text/event-stream": schema{"schema": schema{"type": "string"}, "x-event-data-schema": g.describe(c.Events)}}
				if c.CursorReplay {
					response["content"].(schema)["text/event-stream"].(schema)["x-event-types"] = []string{"snapshot", "reset"}
					response["content"].(schema)["text/event-stream"].(schema)["x-event-id"] = "watermark"
				}
			}
			if c.Idempotency {
				response["description"] = "Committed operation receipt; poll its status and read campaign state separately. Disconnecting does not cancel accepted work."
				response["headers"] = schema{"Location": schema{"schema": schema{"type": "string", "format": "uri-reference"}}}
			}
			if c.CommandKey {
				response["description"] = "Command acknowledgement; observe task state separately. Retry an unknown outcome with the same key and body. Reconnection never issues a command."
			}
			responses[strconv.Itoa(status)] = response
		}
		if c.EmptyPage {
			responses["204"] = schema{"description": "Empty page; no response body"}
		}
		responses["default"] = schema{"description": "Failure, including access checks, validation and unavailable capabilities",
			"content": schema{"application/json": schema{"schema": schema{"$ref": "#/components/schemas/APIError"}}}}
		methods[method] = op
	}
	return paths, nil
}

// Origin filters are required only when deleting an exact recording origin.
func requiredQuery(c api.WireContract, name string) bool {
	if name == "run_id" {
		return true
	}
	if c.Method == "DELETE" && c.Path == "/recordings/by-prefix" {
		return name == "scheme" || name == "host" || name == "port"
	}
	return false
}
