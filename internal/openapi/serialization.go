package openapi

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

type serializedParameter struct {
	text   string
	values url.Values
}

func sortedValueKeys(values url.Values) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// serializeParameter preserves array/object structure using the declared style
// instead of encoding every parameter as a JSON-looking scalar.
func serializeParameter(p *openapi3.Parameter, value any) (serializedParameter, error) {
	out := serializedParameter{values: make(url.Values)}
	if len(p.Content) > 0 {
		// Content-based parameters serialize a media value before URI escaping.
		var text string
		for contentType := range p.Content {
			media, _, err := mime.ParseMediaType(contentType)
			if err != nil {
				return out, fmt.Errorf("invalid parameter content type")
			}
			if media == "application/json" || strings.HasSuffix(media, "+json") {
				encoded, err := json.Marshal(value)
				if err != nil {
					return out, err
				}
				text = string(encoded)
			} else {
				var ok bool
				text, ok = value.(string)
				if !ok {
					return out, fmt.Errorf("non-JSON parameter content requires a textual example")
				}
			}
			break
		}
		switch p.In {
		case "path":
			text = escapeURIComponent(text)
		case "cookie":
			out.values.Set(escapeURIComponent(p.Name), escapeURIComponent(text))
			out.text = text
			return out, nil
		}
		out.text = text
		out.values.Set(p.Name, text)
		return out, nil
	}
	method, err := p.SerializationMethod()
	if err != nil {
		return out, err
	}
	var parts, exploded []string
	object := false
	array := false
	encode := func(v string) string {
		if p.In == "path" {
			return escapeURIComponent(v)
		}
		return v
	}
	switch typed := value.(type) {
	case []any:
		array = true
		for _, item := range typed {
			switch item.(type) {
			case []any, map[string]any:
				return out, fmt.Errorf("nested parameter arrays require parameter.content")
			}
			parts = append(parts, encode(scalarString(item)))
		}
	case map[string]any:
		object = true
		for _, key := range sortedAnyKeys(typed) {
			switch typed[key].(type) {
			case []any, map[string]any:
				return out, fmt.Errorf("nested parameter objects require parameter.content")
			}
			k, v := encode(key), encode(scalarString(typed[key]))
			parts = append(parts, k, v)
			exploded = append(exploded, k+"="+v)
		}
	default:
		parts = []string{encode(scalarString(value))}
	}
	out.text = strings.Join(parts, ",")
	if object && method.Explode {
		out.text = strings.Join(exploded, ",")
	}
	switch method.Style {
	case "simple":
	case "label":
		separator := ","
		if method.Explode {
			separator = "."
		}
		if object && method.Explode {
			parts = exploded
		}
		out.text = "." + strings.Join(parts, separator)
	case "matrix":
		name := escapeURIComponent(p.Name)
		switch {
		case object && method.Explode:
			out.text = ";" + strings.Join(exploded, ";")
		case array && method.Explode:
			var fields []string
			for _, part := range parts {
				fields = append(fields, name+"="+part)
			}
			out.text = ";" + strings.Join(fields, ";")
		default:
			out.text = ";" + name + "=" + strings.Join(parts, ",")
		}
	case "form", "spaceDelimited", "pipeDelimited", "deepObject":
		if method.Style == "deepObject" {
			if !object {
				return out, fmt.Errorf("deepObject requires an object value")
			}
			typed := value.(map[string]any)
			for _, key := range sortedAnyKeys(typed) {
				out.values.Set(p.Name+"["+key+"]", scalarString(typed[key]))
			}
		} else if method.Explode && method.Style == "form" && array {
			for _, part := range parts {
				out.values.Add(p.Name, part)
			}
		} else if method.Explode && method.Style == "form" && object {
			typed := value.(map[string]any)
			for _, key := range sortedAnyKeys(typed) {
				out.values.Set(key, scalarString(typed[key]))
			}
		} else {
			separator := ","
			if method.Style == "spaceDelimited" {
				separator = " "
			}
			if method.Style == "pipeDelimited" {
				separator = "|"
			}
			out.values.Set(p.Name, strings.Join(parts, separator))
		}
	default:
		return out, fmt.Errorf("unsupported parameter style %s", method.Style)
	}
	if p.In == "cookie" {
		for _, key := range sortedValueKeys(out.values) {
			values := out.values[key]
			for i, v := range values {
				values[i] = escapeURIComponent(v)
			}
			delete(out.values, key)
			out.values[escapeURIComponent(key)] = values
		}
	}
	return out, nil
}

// URI template atoms encode delimiters before arrays/objects are joined.
func escapeURIComponent(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func parameterObjectExploded(p *openapi3.Parameter, value any) bool {
	if len(p.Content) > 0 {
		return false
	}
	if _, ok := value.(map[string]any); !ok {
		return false
	}
	method, err := p.SerializationMethod()
	return err == nil && (method.Style == "deepObject" || method.Style == "form" && method.Explode)
}

// Encode query atoms once, retaining style delimiters and safe reserved values.
// Field separators, plus signs, fragments and percent signs remain encoded.
func serializeQueryParameter(p *openapi3.Parameter, value any, serialized serializedParameter) string {
	atom := func(text string) string {
		return strings.ReplaceAll(escapeFormValue(text, p.AllowReserved), "+", "%20")
	}
	if len(p.Content) > 0 {
		return escapeURIComponent(p.Name) + "=" + atom(serialized.text)
	}
	method, _ := p.SerializationMethod()
	if method.Explode && method.Style == "form" || method.Style == "deepObject" {
		var fields []string
		for _, key := range sortedValueKeys(serialized.values) {
			for _, text := range serialized.values[key] {
				fields = append(fields, escapeURIComponent(key)+"="+atom(text))
			}
		}
		return strings.Join(fields, "&")
	}
	var parts []string
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			parts = append(parts, atom(scalarString(item)))
		}
	case map[string]any:
		for _, key := range sortedAnyKeys(v) {
			parts = append(parts, atom(key), atom(scalarString(v[key])))
		}
	default:
		parts = []string{atom(scalarString(value))}
	}
	separator := ","
	if method.Style == "spaceDelimited" {
		separator = "%20"
	}
	if method.Style == "pipeDelimited" {
		separator = "%7C"
	}
	return escapeURIComponent(p.Name) + "=" + strings.Join(parts, separator)
}
