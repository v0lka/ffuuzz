package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

// Only run-bound Stop relaxes key presence; target-producing tools retain theirs.
func TestGRPCStopSchemaKeepsOtherActionKeysRequired(t *testing.T) {
	server, _, _, _ := fixture(t)
	connection := client(t, server)
	list, err := connection.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{
		"stop_grpc_campaign": false, "reproduce_grpc_finding": true,
		"replay_grpc_recording": true, "start_grpc_campaign": true, "replay_grpc": true,
	}
	for _, tool := range list.Tools {
		requiresKey, relevant := wanted[tool.Name]
		if !relevant {
			continue
		}
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Required   []string       `json:"required"`
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		keyRequired, idRequired := false, false
		for _, field := range schema.Required {
			keyRequired = keyRequired || field == "request_key"
			idRequired = idRequired || field == "id"
		}
		if keyRequired != requiresKey {
			t.Fatalf("%s: key required=%v, want %v", tool.Name, keyRequired, requiresKey)
		}
		if tool.Name == "stop_grpc_campaign" && (!idRequired || schema.Properties["tls"] == nil) {
			t.Fatal("Stop lost its required identity or compatible TLS field", string(data))
		}
		delete(wanted, tool.Name)
	}
	if len(wanted) != 0 {
		t.Fatal("missing action schemas", wanted)
	}
	for _, name := range []string{"reproduce_grpc_finding", "replay_grpc_recording"} {
		if !call(t, connection, name, map[string]any{"id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}).IsError {
			t.Fatal(name, "accepted a missing key")
		}
	}
}
