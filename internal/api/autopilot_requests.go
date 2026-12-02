package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const maxAutopilotRequestBytes = 256 << 10

func autopilotRequestKey(c *gin.Context) (string, bool) {
	values := c.Request.Header.Values("Idempotency-Key")
	if len(values) == 1 {
		parsed, err := uuid.Parse(values[0])
		if err == nil && parsed.String() == values[0] {
			return values[0], true
		}
	}
	errorResponse(c, http.StatusBadRequest, "INVALID_REQUEST_KEY", "one canonical UUID Idempotency-Key header is required")
	return "", false
}

func bindAutopilotJSON(c *gin.Context, dst any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxAutopilotRequestBytes))
	if err == nil && (!autopilotStrictObject(data) || !autopilotRequestFields(data, reflect.TypeOf(dst))) {
		err = errors.New("invalid JSON object")
	}
	if err == nil {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		err = decoder.Decode(dst)
	}
	if err != nil {
		requestJSONError(c, err, "INVALID_BODY", "one strict JSON object without duplicate keys or null values is required", "autopilot request exceeds 256 KiB")
		return false
	}
	return true
}

// encoding/json accepts case-insensitive field aliases. Authority commands use
// the exact documented spellings so differently-cased keys cannot overwrite a
// value that an earlier validator interpreted as a different property.
func autopilotRequestFields(data []byte, shape reflect.Type) bool {
	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil || fields == nil {
			return false
		}
		allowed := make(map[string]reflect.Type, shape.NumField())
		for i := 0; i < shape.NumField(); i++ {
			field := shape.Field(i)
			name := field.Tag.Get("json")
			for j, c := range name {
				if c == ',' {
					name = name[:j]
					break
				}
			}
			if field.IsExported() && name != "" && name != "-" {
				allowed[name] = field.Type
			}
		}
		for name, value := range fields {
			field, ok := allowed[name]
			if !ok || !autopilotRequestFields(value, field) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		var values []json.RawMessage
		if json.Unmarshal(data, &values) != nil || values == nil {
			return false
		}
		for _, value := range values {
			if !autopilotRequestFields(value, shape.Elem()) {
				return false
			}
		}
	}
	return true
}

// Authority-bearing commands reject ambiguous documents before decoding into
// their typed application request. Work is bounded by bytes, nodes and depth.
func autopilotStrictObject(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	nodes := 0
	var read func(int) bool
	read = func(depth int) bool {
		nodes++
		if depth > 32 || nodes > 32768 {
			return false
		}
		token, err := decoder.Token()
		if err != nil || token == nil {
			return false
		}
		delim, container := token.(json.Delim)
		if !container {
			return depth > 0
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				name, ok := key.(string)
				if err != nil || !ok || seen[name] {
					return false
				}
				seen[name] = true
				if !read(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			if depth == 0 {
				return false
			}
			for decoder.More() {
				if !read(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim(']')
		}
		return false
	}
	if !read(0) {
		return false
	}
	_, err := decoder.Token()
	return errors.Is(err, io.EOF)
}

func autopilotEmptyBody(c *gin.Context) bool {
	if c.Request.Body == nil {
		return true
	}
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
	if err != nil || len(bytes.TrimSpace(data)) != 0 {
		requestJSONError(c, err, "INVALID_BODY", "this command accepts no request body", "this command accepts no request body")
		return false
	}
	return true
}

func autopilotCursor(c *gin.Context, stream bool) (int64, bool) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_CURSOR", "invalid event cursor query")
		return 0, false
	}
	values, supplied := query["after"]
	if supplied && len(values) != 1 {
		errorResponse(c, http.StatusBadRequest, "INVALID_CURSOR", "one non-negative after cursor is required")
		return 0, false
	}
	raw := "0"
	if supplied {
		raw = values[0]
	}
	if stream {
		headers := c.Request.Header.Values("Last-Event-ID")
		if len(headers) > 1 || len(headers) == 1 && supplied && headers[0] != raw {
			errorResponse(c, http.StatusBadRequest, "INVALID_CURSOR", "event cursors must agree")
			return 0, false
		}
		if len(headers) == 1 {
			raw = headers[0]
		}
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 || strconv.FormatInt(value, 10) != raw {
		errorResponse(c, http.StatusBadRequest, "INVALID_CURSOR", "after must be a non-negative decimal cursor")
		return 0, false
	}
	return value, true
}
