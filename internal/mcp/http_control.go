package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Inspect only a bounded, authenticated request, then replay its exact bytes.
func readControlRequest(w http.ResponseWriter, r *http.Request) bool {
	const maxControlBytes = 64 << 10
	if r.Body == nil || r.ContentLength > maxControlBytes {
		return false
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxControlBytes))
	if err != nil {
		// Retain the read deadline for net/http's rejected-body drain.
		w.Header().Set("Connection", "close")
		return false
	}
	_ = controller.SetReadDeadline(time.Time{})
	r.Body = &replayedBody{Reader: bytes.NewReader(body), Closer: r.Body}
	message, ok := uniqueJSONObject(body)
	var version string
	if !ok || json.Unmarshal(message["jsonrpc"], &version) != nil || version != "2.0" {
		return false
	}
	var method string
	if json.Unmarshal(message["method"], &method) != nil {
		return false
	}
	if method == "notifications/cancelled" {
		return true
	}
	if method != "tools/call" {
		return false
	}
	params, ok := uniqueJSONObject(message["params"])
	if !ok {
		return false
	}
	var name string
	if json.Unmarshal(params["name"], &name) != nil {
		return false
	}
	switch name {
	case "stop_campaign", "stop_crawl", "stop_grpc_campaign", "cancel_llm_report":
		return true
	default:
		return false
	}
}

type replayedBody struct {
	io.Reader
	io.Closer
}

// Duplicate routing keys must not disagree with the SDK's interpretation.
func uniqueJSONObject(data []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		key, ok := token.(string)
		if !ok {
			return nil, false
		}
		for _, routingKey := range []string{"jsonrpc", "method", "params", "name"} {
			if strings.EqualFold(key, routingKey) {
				key = routingKey
				break
			}
		}
		if fields[key] != nil {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	return fields, decoder.Decode(new(any)) == io.EOF
}
