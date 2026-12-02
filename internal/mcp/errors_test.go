package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

// Invalid SDK input must never become an oversized or reflected error response.
func TestSDKErrorsAreBoundedAndOmitClientValues(t *testing.T) {
	s, _, _, _ := fixture(t)
	c := client(t, s)
	for _, arguments := range []json.RawMessage{
		json.RawMessage(`{"limit":"PRIVATE_ARGUMENT_PASSWORD"}`),
		json.RawMessage(`{"limit":1,"` + strings.Repeat("PRIVATE_KEY_", 30000) + `":true}`),
	} {
		result := call(t, c, "get_endpoint_tree", arguments)
		encoded, err := json.Marshal(result)
		if err != nil || !result.IsError || len(encoded) > operations.MaxOutputBytes || strings.Contains(string(encoded), "PRIVATE_") {
			t.Fatal("unsafe schema error", err, len(encoded))
		}
	}
	name := strings.Repeat("PRIVATE_LOOKUP_", 20000)
	_, promptErr := c.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: name})
	_, resourceErr := c.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "ffuuzz://unknown/" + name})
	for _, err := range []error{promptErr, resourceErr} {
		var wire *jsonrpc.Error
		if !errors.As(err, &wire) {
			t.Fatal("protocol error code was lost", err)
		}
		encoded, encodeErr := json.Marshal(wire)
		if encodeErr != nil || len(encoded) > operations.MaxOutputBytes || len(wire.Data) != 0 || strings.Contains(string(encoded), "PRIVATE_") {
			t.Fatal("unsafe lookup error", encodeErr, len(encoded))
		}
	}
	result := call(t, c, "get_finding_detail", map[string]string{"finding_id": "bad"})
	encoded, _ := json.Marshal(result)
	if !result.IsError || !strings.Contains(string(encoded), "INVALID_ID") {
		t.Fatal("application error code was lost")
	}
}
