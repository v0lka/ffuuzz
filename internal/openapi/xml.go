package openapi

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"

	"ffuuzz/internal/httputil"

	"github.com/getkin/kin-openapi/openapi3"
)

// The SDK validates examples as JSON values even for XML media. Temporarily
// omit only serialized XML examples; keep normal schema/example checks intact.
func validateAPIDocument(ctx context.Context, doc *openapi3.T) error {
	var restore []func()
	var mediaError error
	defer func() {
		for _, undo := range restore {
			undo()
		}
	}()
	visit := func(content openapi3.Content) {
		for mediaType, media := range content {
			if !httputil.ValidMediaType(mediaType) {
				mediaError = fmt.Errorf("invalid content media type")
				return
			}
			if media == nil || !strings.Contains(strings.ToLower(mediaType), "xml") {
				continue
			}
			if _, ok := media.Example.(string); ok {
				old := media.Example
				media.Example = nil
				restore = append(restore, func() { media.Example = old })
			}
			for _, ref := range media.Examples {
				if ref != nil && ref.Value != nil {
					if _, ok := ref.Value.Value.(string); ok {
						old := ref.Value.Value
						ref.Value.Value = nil
						restore = append(restore, func() { ref.Value.Value = old })
					}
				}
			}
		}
	}
	for _, item := range doc.Paths.Map() {
		if item == nil {
			continue
		}
		for _, op := range item.Operations() {
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				visit(op.RequestBody.Value.Content)
			}
			if op.Responses != nil {
				for _, ref := range op.Responses.Map() {
					if ref != nil && ref.Value != nil {
						visit(ref.Value.Content)
					}
				}
			}
		}
	}
	if mediaError != nil {
		return mediaError
	}
	return doc.Validate(ctx)
}

// XML seeds use the same validated logical value as JSON, then apply XML metadata.
// The encoder escapes data and a bounded writer prevents oversized output.
func serializeXMLBody(value any, ref *openapi3.SchemaRef) ([]byte, error) {
	var schema *openapi3.Schema
	name := "root"
	if ref != nil {
		schema = ref.Value
		if ref.Ref != "" {
			parts := strings.Split(ref.Ref, "/")
			name = parts[len(parts)-1]
		}
	}
	var out bodyBuffer
	encoder := xml.NewEncoder(&out)
	nodes := 0
	if err := writeXMLValue(encoder, name, schema, value, 0, &nodes); err != nil {
		return nil, err
	}
	if err := encoder.Flush(); err != nil {
		return nil, err
	}
	if err := validateXMLBody(out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// XML names are explicit metadata, never markup supplied through example values.
func validXMLName(name string) bool {
	if name == "" || len(name) > 256 {
		return false
	}
	for i, r := range name {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r) && r != '-' && r != '.') {
			return false
		}
	}
	return true
}

func xmlElement(name string, schema *openapi3.Schema) (xml.StartElement, error) {
	var meta *openapi3.XML
	if schema != nil {
		meta = schema.XML
	}
	if meta != nil && meta.Name != "" {
		name = meta.Name
	}
	if !validXMLName(name) {
		return xml.StartElement{}, fmt.Errorf("invalid XML element or attribute name")
	}
	start := xml.StartElement{Name: xml.Name{Local: name}}
	if meta == nil {
		return start, nil
	}
	if meta.Prefix != "" && (!validXMLName(meta.Prefix) || strings.EqualFold(meta.Prefix, "xmlns") || strings.EqualFold(meta.Prefix, "xml") || meta.Namespace == "") {
		return start, fmt.Errorf("XML prefix requires a valid namespace")
	}
	if meta.Namespace != "" {
		ns, err := url.Parse(meta.Namespace)
		if err != nil || !ns.IsAbs() || strings.IndexFunc(meta.Namespace, unicode.IsSpace) >= 0 {
			return start, fmt.Errorf("XML namespace must be an absolute URI")
		}
		attribute := "xmlns"
		if meta.Prefix != "" {
			start.Name.Local = meta.Prefix + ":" + name
			attribute += ":" + meta.Prefix
		}
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: attribute}, Value: meta.Namespace})
	}
	return start, nil
}

func writeXMLValue(enc *xml.Encoder, name string, schema *openapi3.Schema, value any, depth int, nodes *int) error {
	*nodes++
	if depth > 32 || *nodes > 4096 {
		return fmt.Errorf("XML seed exceeds depth or element budget")
	}
	if value == nil {
		return fmt.Errorf("XML null representation requires a textual example")
	}
	if items, ok := value.([]any); ok {
		var itemSchema *openapi3.Schema
		if schema != nil && schema.Items != nil {
			itemSchema = schema.Items.Value
		}
		wrapped := schema != nil && schema.XML != nil && schema.XML.Wrapped
		if depth == 0 && !wrapped {
			return fmt.Errorf("root XML array requires xml.wrapped and a wrapper name")
		}
		var wrapper xml.StartElement
		if wrapped {
			start, err := xmlElement(name, schema)
			if err != nil {
				return err
			}
			if err := enc.EncodeToken(start); err != nil {
				return err
			}
			wrapper = start
		}
		// An unwrapped array uses its property name unless items.xml overrides it.
		for _, item := range items {
			if err := writeXMLValue(enc, name, itemSchema, item, depth+1, nodes); err != nil {
				return err
			}
		}
		if wrapped {
			return enc.EncodeToken(wrapper.End())
		}
		return nil
	}
	start, err := xmlElement(name, schema)
	if err != nil {
		return err
	}
	object, isObject := value.(map[string]any)
	if isObject {
		for _, key := range sortedAnyKeys(object) {
			prop := propertySchema(schema, key, map[*openapi3.Schema]bool{})
			if prop == nil || prop.XML == nil || !prop.XML.Attribute {
				continue
			}
			attribute, err := xmlElement(key, prop)
			if err != nil {
				return err
			}
			switch object[key].(type) {
			case map[string]any, []any, nil:
				return fmt.Errorf("XML attributes require scalar values")
			}
			if prop.XML.Namespace != "" && prop.XML.Prefix == "" {
				return fmt.Errorf("namespaced XML attributes require a prefix")
			}
			for _, declaration := range attribute.Attr {
				found := false
				for _, existing := range start.Attr {
					if existing.Name == declaration.Name {
						if existing.Value != declaration.Value {
							return fmt.Errorf("conflicting XML namespace declarations")
						}
						found = true
					}
				}
				if !found {
					start.Attr = append(start.Attr, declaration)
				}
			}
			start.Attr = append(start.Attr, xml.Attr{Name: attribute.Name, Value: scalarString(object[key])})
		}
	}
	if err := enc.EncodeToken(start); err != nil {
		return err
	}
	if isObject {
		for _, key := range sortedAnyKeys(object) {
			prop := propertySchema(schema, key, map[*openapi3.Schema]bool{})
			if prop != nil && prop.XML != nil && prop.XML.Attribute {
				continue
			}
			if err := writeXMLValue(enc, key, prop, object[key], depth+1, nodes); err != nil {
				return err
			}
		}
	} else if err := enc.EncodeToken(xml.CharData(scalarString(value))); err != nil {
		return err
	}
	return enc.EncodeToken(start.End())
}

// Literal examples must be one complete XML document; DTDs are never interpreted.
func validateXMLBody(body []byte) error {
	if len(body) > maxSerializedBody {
		return fmt.Errorf("XML request body exceeds 2 MiB")
	}
	decoder := xml.NewDecoder(bytes.NewReader(body))
	depth, roots, nodes := 0, 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid XML request body")
		}
		nodes++
		if nodes > 32768 {
			return fmt.Errorf("XML request body exceeds token budget")
		}
		switch token := token.(type) {
		case xml.StartElement:
			// Duplicate expanded names are invalid even when prefixes differ.
			seen := map[xml.Name]bool{}
			for _, attribute := range token.Attr {
				if seen[attribute.Name] {
					return fmt.Errorf("duplicate XML attribute")
				}
				seen[attribute.Name] = true
			}
			if depth == 0 {
				roots++
			}
			depth++
			if depth > 64 {
				return fmt.Errorf("XML request body exceeds depth budget")
			}
		case xml.EndElement:
			depth--
		case xml.Directive:
			return fmt.Errorf("XML examples must not contain DTD or directives")
		case xml.ProcInst:
			if token.Target != "xml" || roots != 0 {
				return fmt.Errorf("XML examples must not contain processing instructions")
			}
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(token)) > 0 {
				return fmt.Errorf("XML example has data outside root")
			}
		}
	}
	if roots != 1 || depth != 0 {
		return fmt.Errorf("XML request body requires exactly one root element")
	}
	return nil
}
