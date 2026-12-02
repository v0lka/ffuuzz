package openapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"golang.org/x/net/http/httpguts"
)

const maxSerializedBody = 2 << 20

type bodyField struct {
	name, value, contentType, filename string
	headers                            textproto.MIMEHeader
	allowReserved                      bool
}

type bodyBuffer struct{ bytes.Buffer }

func (b *bodyBuffer) Write(p []byte) (int, error) {
	if len(p) > maxSerializedBody-b.Len() {
		return 0, fmt.Errorf("serialized request body exceeds 2 MiB")
	}
	return b.Buffer.Write(p)
}

func propertySchema(schema *openapi3.Schema, name string, seen map[*openapi3.Schema]bool) *openapi3.Schema {
	if schema == nil || seen[schema] {
		return nil
	}
	seen[schema] = true
	if ref := schema.Properties[name]; ref != nil {
		return ref.Value
	}
	for _, ref := range schema.AllOf {
		if ref != nil {
			if found := propertySchema(ref.Value, name, seen); found != nil {
				return found
			}
		}
	}
	return nil
}

func rawBodyMedia(parsed ParseResult, ct string) map[string]any {
	root, _, op := operationRaw(parsed)
	m, _ := resolveRaw(root, rawChild(root, rawChild(root, rawChild(root, op, "requestBody"), "content"), ct)).(map[string]any)
	return m
}

// Explicit style/explode/allowReserved selects RFC6570 serialization in 3.1.
// Presence matters even for allowReserved:false. Without these fields, 3.1
// uses content-based serialization; 3.0 URL-encoded forms default to form style.
func bodyUsesStyle(enc *openapi3.Encoding, raw map[string]any, version string, multipartBody bool) bool {
	for _, k := range []string{"style", "explode", "allowReserved"} {
		if _, exists := raw[k]; exists {
			return true
		}
	}
	if enc != nil && (enc.Style != "" || enc.Explode != nil || enc.AllowReserved) {
		return true
	}
	return !strings.HasPrefix(version, "3.1.") && !multipartBody
}

func bodyContentType(schema *openapi3.Schema, value any, version string) string {
	if schema != nil && schemaType(schema) == "array" && schema.Items != nil {
		return bodyContentType(schema.Items.Value, nil, version)
	}
	if schema != nil && !strings.HasPrefix(version, "3.1.") && schema.Format == "binary" {
		return "application/octet-stream"
	}
	if schema != nil && schema.ContentEncoding != "" {
		return "application/octet-stream"
	}
	if _, ok := value.(map[string]any); ok {
		return "application/json"
	}
	if schema != nil && schemaType(schema) == "object" {
		return "application/json"
	}
	return "text/plain"
}

func serializeBodyFields(value any, media *openapi3.MediaType, parsed ParseResult, multipartBody bool) ([]byte, string, error) {
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("form bodies require an object schema or example")
	}
	var fields []bodyField
	var schema *openapi3.Schema
	if media.Schema != nil {
		schema = media.Schema.Value
	}
	ct := "application/x-www-form-urlencoded"
	if multipartBody {
		ct = "multipart/form-data"
	}
	rawMedia := rawBodyMedia(parsed, ct)
	rawEncodings, _ := rawMedia["encoding"].(map[string]any)
	for _, name := range sortedAnyKeys(obj) {
		if !httpguts.ValidHeaderFieldValue(name) {
			return nil, "", fmt.Errorf("invalid form field name")
		}
		enc := media.Encoding[name]
		rawEncoding, _ := rawEncodings[name].(map[string]any)
		prop := propertySchema(schema, name, map[*openapi3.Schema]bool{})
		partHeaders, err := bodyPartHeaders(enc)
		if err != nil {
			return nil, "", err
		}
		if bodyUsesStyle(enc, rawEncoding, parsed.SourceVersion, multipartBody) {
			p := &openapi3.Parameter{Name: name, In: "query"}
			if enc != nil {
				p.Style, p.Explode = enc.Style, enc.Explode
			}
			serialized, err := serializeParameter(p, obj[name])
			if err != nil {
				return nil, "", fmt.Errorf("form field %s: %w", name, err)
			}
			for _, key := range sortedValueKeys(serialized.values) {
				for _, text := range serialized.values[key] {
					fields = append(fields, bodyField{name: key, value: text, contentType: "text/plain", headers: partHeaders, allowReserved: enc != nil && enc.AllowReserved})
				}
			}
		} else {
			values := []any{obj[name]}
			if array, ok := obj[name].([]any); ok {
				values = array
			}
			for _, item := range values {
				itemSchema := prop
				if prop != nil && prop.Items != nil {
					itemSchema = prop.Items.Value
				}
				contentType := bodyContentType(itemSchema, item, parsed.SourceVersion)
				if enc != nil && enc.ContentType != "" {
					// A concrete first alternative is deterministic. Wildcards
					// cannot describe the actual Content-Type of a MIME part.
					contentType = strings.TrimSpace(strings.Split(enc.ContentType, ",")[0])
				}
				base, _, err := mime.ParseMediaType(contentType)
				if err != nil || strings.Contains(base, "*") || !httpguts.ValidHeaderFieldValue(contentType) {
					return nil, "", fmt.Errorf("invalid or non-concrete encoding contentType")
				}
				text := scalarString(item)
				if base == "application/json" || strings.HasSuffix(base, "+json") {
					b, err := json.Marshal(item)
					if err != nil {
						return nil, "", err
					}
					text = string(b)
				} else {
					switch item.(type) {
					case map[string]any, []any:
						return nil, "", fmt.Errorf("structured form values require a JSON contentType or explicit style")
					}
				}
				filename := ""
				if base == "application/octet-stream" {
					filename = name + ".bin"
				}
				fields = append(fields, bodyField{name: name, value: text, contentType: contentType, filename: filename, headers: partHeaders})
			}
		}
		if len(fields) > 4096 {
			return nil, "", fmt.Errorf("form exceeds 4096 fields/parts")
		}
	}
	var buf bodyBuffer
	if !multipartBody {
		for i, field := range fields {
			prefix := ""
			if i > 0 {
				prefix = "&"
			}
			text := prefix + url.QueryEscape(field.name) + "=" + escapeFormValue(field.value, field.allowReserved)
			if _, err := buf.Write([]byte(text)); err != nil {
				return nil, "", err
			}
		}
		return buf.Bytes(), ct, nil
	}
	writer := multipart.NewWriter(&buf)
	material, err := json.Marshal(value)
	if err != nil {
		return nil, "", err
	}
	hash := sha256.Sum256(material)
	if err := writer.SetBoundary("ffuuzz-openapi-" + hex.EncodeToString(hash[:16])); err != nil {
		return nil, "", err
	}
	for _, field := range fields {
		h := make(textproto.MIMEHeader)
		for k, values := range field.headers {
			h[k] = append([]string(nil), values...)
		}
		disposition := map[string]string{"name": field.name}
		if field.filename != "" {
			disposition["filename"] = field.filename
		}
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", disposition))
		h.Set("Content-Type", field.contentType)
		part, err := writer.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write([]byte(field.value)); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}

// Preserve URI reserved characters which are safe in a form value. Characters
// introducing fields, spaces, fragments or percent escapes stay escaped.
func escapeFormValue(s string, allowReserved bool) string {
	out := url.QueryEscape(s)
	if allowReserved {
		for _, ch := range []string{":", "/", "?", "@", "!", "$", "'", "(", ")", "*", ","} {
			out = strings.ReplaceAll(out, url.QueryEscape(ch), ch)
		}
	}
	return out
}

func bodyPartHeaders(enc *openapi3.Encoding) (textproto.MIMEHeader, error) {
	out := make(textproto.MIMEHeader)
	if enc == nil {
		return out, nil
	}
	if len(enc.Headers) > 64 {
		return nil, fmt.Errorf("multipart part exceeds 64 headers")
	}
	total := 0
	for name, ref := range enc.Headers {
		if strings.EqualFold(name, "Content-Type") {
			continue
		}
		if !httpguts.ValidHeaderFieldName(name) || strings.EqualFold(name, "Content-Disposition") {
			return nil, fmt.Errorf("invalid or reserved multipart header")
		}
		if ref == nil || ref.Value == nil {
			return nil, fmt.Errorf("unresolved multipart header")
		}
		p := ref.Value.Parameter
		p.Name, p.In = name, "header"
		value, err := parameterSeedValue(&p, parameterSchema(&p))
		if err != nil {
			return nil, err
		}
		serialized, err := serializeParameter(&p, value)
		if err != nil {
			return nil, err
		}
		if !httpguts.ValidHeaderFieldValue(serialized.text) {
			return nil, fmt.Errorf("invalid multipart header value")
		}
		total += len(name) + len(serialized.text)
		if len(serialized.text) > 8192 || total > 64<<10 {
			return nil, fmt.Errorf("multipart header size exceeded")
		}
		out.Set(name, serialized.text)
	}
	return out, nil
}
