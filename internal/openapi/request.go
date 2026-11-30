package openapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/getkin/kin-openapi/openapi3"

	"ffuuzz/internal/model"
)

func buildExchange(specPath, method string, pathItem *openapi3.PathItem, op *openapi3.Operation, base *url.URL, started time.Time, parsed ParseResult) (model.Exchange, error) {
	parsed.operationPath, parsed.operationMethod = specPath, strings.ToLower(method)
	params := mergeParameters(pathItem.Parameters, op.Parameters)
	actualPath := specPath
	var query []string
	headers := make(map[string][]string)
	cookies := make([]string, 0)
	hints := make([]model.ParameterHint, 0, len(params)+8)

	for _, p := range params {
		if err := parsed.ctx.Err(); err != nil {
			return model.Exchange{}, err
		}
		if p == nil || p.Value == nil {
			continue
		}
		param := p.Value
		schema := parameterSchema(param)
		if err := validateHintSchema(schema, make(map[*openapi3.Schema]bool), 0, new(int)); err != nil {
			return model.Exchange{}, err
		}
		// Parameter/media examples override schema examples and defaults.
		var value any
		example, hasExample := literalExample(parsed, parameterRaw(parsed, param))
		if !hasExample {
			for contentType := range param.Content {
				root, _, _ := operationRaw(parsed)
				media, _ := resolveRaw(root, rawChild(root, parameterRaw(parsed, param)["content"], contentType)).(map[string]any)
				example, hasExample = literalExample(parsed, media)
			}
		}
		if hasExample {
			value = example
		} else {
			var err error
			value, err = parameterSeedValue(param, schema)
			if err != nil {
				return model.Exchange{}, fmt.Errorf("parameter %s: %w", param.Name, err)
			}
			if param.Example == nil && len(param.Examples) == 0 {
				value = originalSeed(parsed, parameterRawSchema(parsed, param), value)
			}
		}
		if schema != nil {
			if err := validateSeed(parsed, schema, value, parameterRawSchema(parsed, param)); err != nil {
				return model.Exchange{}, fmt.Errorf("cannot generate valid parameter %s; provide an example: %w", param.Name, err)
			}
		}
		serialized, err := serializeParameter(param, value)
		if err != nil {
			return model.Exchange{}, err
		}
		text := scalarString(value)
		hint := hintFromSchema(param.Name, param.In, "", schema, param.Required, text)
		hint.PathTemplate = specPath
		for contentType := range param.Content {
			hint.ContentType = contentType
		}
		if param.In == "path" {
			hint.PathStyle, hint.SerializedValue = param.Style, serialized.text
		}
		// Exploded objects use their actual query/cookie fields as mutation targets.
		if (param.In == "query" || param.In == "cookie") && parameterObjectExploded(param, value) {
			for _, key := range slices.Sorted(maps.Keys(value.(map[string]any))) {
				wireName := key
				if param.Style == "deepObject" {
					wireName = param.Name + "[" + key + "]"
				}
				child := propertySchema(schema, key, map[*openapi3.Schema]bool{})
				hints = append(hints, hintFromSchema(wireName, param.In, "", child, param.Required, scalarString(value.(map[string]any)[key])))
			}
		} else {
			hints = append(hints, hint)
		}
		switch param.In {
		case openapi3.ParameterInPath:
			actualPath = strings.ReplaceAll(actualPath, "{"+param.Name+"}", serialized.text)
		case openapi3.ParameterInQuery:
			query = append(query, serializeQueryParameter(param, value, serialized))
		case openapi3.ParameterInHeader:
			if !httpguts.ValidHeaderFieldName(param.Name) || !httpguts.ValidHeaderFieldValue(serialized.text) {
				return model.Exchange{}, fmt.Errorf("invalid generated request header")
			}
			headers[param.Name] = []string{serialized.text}
		case openapi3.ParameterInCookie:
			for _, key := range sortedValueKeys(serialized.values) {
				for _, value := range serialized.values[key] {
					cookies = append(cookies, key+"="+value)
				}
			}
		}

	}
	if len(cookies) > 0 {
		headers["Cookie"] = []string{strings.Join(cookies, "; ")}
	}
	if strings.ContainsAny(actualPath, "{}") {
		return model.Exchange{}, fmt.Errorf("path has an unresolved parameter")
	}
	actualPath = joinURLPath(base.EscapedPath(), actualPath)

	bodyB64, bodyHeaders, bodyHints, err := buildRequestBody(op.RequestBody, parsed)
	if err != nil {
		return model.Exchange{}, err
	}
	for name, values := range bodyHeaders {
		headers[name] = values
	}
	hints = append(hints, bodyHints...)

	status, respHeaders, respBody := buildPlaceholderResponse(op.Responses)
	requestID := op.OperationID
	if requestID == "" {
		requestID = strings.ToLower(method) + "-" + strings.Trim(strings.ReplaceAll(specPath, "/", "-"), "-")
	}
	if requestID == "" {
		requestID = strings.ToLower(method) + "-root"
	}

	return model.Exchange{
		RequestID:  "openapi-" + requestID,
		StartedAt:  started,
		DurationMs: 0,
		Request: model.RequestData{
			Method:      method,
			Path:        actualPath,
			Query:       strings.Join(query, "&"),
			Headers:     headers,
			BodyB64:     bodyB64,
			SchemaHints: hints,
		},
		Response: model.ResponseData{
			Status:  status,
			Headers: respHeaders,
			BodyB64: respBody,
		},
	}, nil
}

func buildRequestBody(ref *openapi3.RequestBodyRef, parsed ParseResult) (string, map[string][]string, []model.ParameterHint, error) {
	if ref == nil || ref.Value == nil || len(ref.Value.Content) == 0 {
		return "", nil, nil, nil
	}
	contentType, media := preferredMedia(ref.Value.Content)
	if media == nil {
		return "", nil, nil, nil
	}
	value, literal := literalExample(parsed, rawBodyMedia(parsed, contentType))
	if !literal {
		value = media.Example
	}
	if !literal && value == nil {
		value = firstExample(media.Examples)
	}
	// Textual XML examples describe wire bytes rather than a JSON schema value.
	if strings.Contains(strings.ToLower(contentType), "xml") {
		if text, ok := value.(string); ok {
			if err := validateXMLBody([]byte(text)); err != nil {
				return "", nil, nil, err
			}
			return base64.StdEncoding.EncodeToString([]byte(text)), map[string][]string{"Content-Type": {contentType}}, nil, nil
		}
	}
	if !literal && value == nil && media.Schema != nil {
		var err error
		value, err = seedValue(media.Schema.Value, make(map[*openapi3.Schema]bool), 0, false)
		if err != nil {
			return "", nil, nil, err
		}
		value = originalSeed(parsed, bodyRawSchema(parsed, contentType), value)
	}
	if media.Schema != nil && media.Schema.Value != nil {
		if err := validateSeed(parsed, media.Schema.Value, value, bodyRawSchema(parsed, contentType)); err != nil {
			return "", nil, nil, fmt.Errorf("cannot generate a valid request body; provide an example: %w", err)
		}
	}
	headers := map[string][]string{"Content-Type": {contentType}}
	location := "body"
	if strings.Contains(contentType, "application/x-www-form-urlencoded") || strings.Contains(contentType, "multipart/form-data") {
		location = "form"
	}
	var hints []model.ParameterHint
	if media.Schema != nil && media.Schema.Value != nil && !strings.Contains(strings.ToLower(contentType), "xml") {
		if err := validateHintSchema(media.Schema.Value, make(map[*openapi3.Schema]bool), 0, new(int)); err != nil {
			return "", nil, nil, err
		}
		collectBodyHints(media.Schema.Value, location, "", &hints, value)
	}

	switch {
	case strings.Contains(strings.ToLower(contentType), "xml"):
		body, err := serializeXMLBody(value, media.Schema)
		return base64.StdEncoding.EncodeToString(body), headers, nil, err
	case strings.Contains(contentType, "application/x-www-form-urlencoded"):
		body, _, err := serializeBodyFields(value, media, parsed, false)
		return base64.StdEncoding.EncodeToString(body), headers, hints, err
	case strings.Contains(contentType, "multipart/form-data"):
		body, ct, err := serializeBodyFields(value, media, parsed, true)
		headers["Content-Type"] = []string{ct}
		return base64.StdEncoding.EncodeToString(body), headers, hints, err
	default:
		var body []byte
		var err error
		if strings.Contains(contentType, "json") || strings.HasSuffix(strings.ToLower(contentType), "+json") {
			body, err = json.Marshal(value)
		} else if text, ok := value.(string); ok {
			body = []byte(text)
		} else {
			switch value.(type) {
			case map[string]any, []any:
				return "", nil, nil, fmt.Errorf("this request media type requires a textual example")
			default:
				body = []byte(scalarString(value))
			}
		}
		if err != nil {
			return "", nil, nil, fmt.Errorf("marshal request body example: %w", err)
		}
		if len(body) > maxSerializedBody {
			return "", nil, nil, fmt.Errorf("request body exceeds 2 MiB")
		}
		return base64.StdEncoding.EncodeToString(body), headers, hints, nil
	}
}

func buildPlaceholderResponse(responses *openapi3.Responses) (int, map[string][]string, string) {
	headers := map[string][]string{"X-FFUUZZ-Placeholder": {"openapi"}}
	if responses == nil || responses.Len() == 0 {
		return http.StatusOK, headers, ""
	}
	keys := slices.Sorted(maps.Keys(responses.Map()))
	selected := ""
	for _, key := range keys {
		code, err := strconv.Atoi(key)
		if err == nil && code >= 200 && code < 300 {
			selected = key
			break
		}
	}
	if selected == "" {
		if responses.Default() != nil {
			selected = "default"
		} else if len(keys) > 0 {
			selected = keys[0]
		}
	}
	status := http.StatusOK
	if code, err := strconv.Atoi(selected); err == nil && code >= 100 && code <= 599 {
		status = code
	}
	ref := responses.Value(selected)
	if ref == nil || ref.Value == nil || len(ref.Value.Content) == 0 {
		return status, headers, ""
	}
	contentType, media := preferredMedia(ref.Value.Content)
	if media == nil {
		return status, headers, ""
	}
	headers["Content-Type"] = []string{contentType}
	value := media.Example
	if value == nil {
		value = firstExample(media.Examples)
	}
	if value == nil && media.Schema != nil {
		var err error
		value, err = seedValue(media.Schema.Value, make(map[*openapi3.Schema]bool), 0, true)
		if err != nil {
			return status, headers, ""
		}
	}
	body, err := json.Marshal(value)
	if err != nil {
		return status, headers, ""
	}
	return status, headers, base64.StdEncoding.EncodeToString(body)
}

func mergeParameters(pathParams, opParams openapi3.Parameters) openapi3.Parameters {
	byKey := make(map[string]*openapi3.ParameterRef)
	for _, p := range pathParams {
		if p != nil && p.Value != nil {
			byKey[p.Value.In+"\x00"+p.Value.Name] = p
		}
	}
	for _, p := range opParams {
		if p != nil && p.Value != nil {
			byKey[p.Value.In+"\x00"+p.Value.Name] = p
		}
	}
	keys := slices.Sorted(maps.Keys(byKey))
	out := make(openapi3.Parameters, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

func parameterSchema(p *openapi3.Parameter) *openapi3.Schema {
	if p == nil {
		return nil
	}
	if p.Schema != nil {
		return p.Schema.Value
	}
	for _, media := range p.Content {
		if media != nil && media.Schema != nil {
			return media.Schema.Value
		}
	}
	return nil
}

func parameterSeedValue(p *openapi3.Parameter, schema *openapi3.Schema) (any, error) {
	if p != nil && p.Example != nil {
		return p.Example, nil
	}
	if p != nil {
		if ex := firstExample(p.Examples); ex != nil {
			return ex, nil
		}
		// OpenAPI разрешает example/examples внутри parameter.content, учитываем их до schema fallback.
		keys := slices.Sorted(maps.Keys(p.Content))
		for _, contentType := range keys {
			media := p.Content[contentType]
			if media == nil {
				continue
			}
			if media.Example != nil {
				return media.Example, nil
			}
			if ex := firstExample(media.Examples); ex != nil {
				return ex, nil
			}
		}
	}
	if schema == nil {
		return "value", nil
	}
	return seedValue(schema, make(map[*openapi3.Schema]bool), 0, false)
}

func preferredMedia(content openapi3.Content) (string, *openapi3.MediaType) {
	for _, preferred := range []string{"application/json", "application/x-www-form-urlencoded", "multipart/form-data"} {
		if media := content.Get(preferred); media != nil {
			return preferred, media
		}
	}
	keys := slices.Sorted(maps.Keys(content))
	if len(keys) == 0 {
		return "", nil
	}
	return keys[0], content[keys[0]]
}

func firstExample(examples openapi3.Examples) any {
	keys := slices.Sorted(maps.Keys(examples))
	for _, k := range keys {
		ref := examples[k]
		if ref != nil && ref.Value != nil && ref.Value.Value != nil {
			return ref.Value.Value
		}
	}
	return nil
}
