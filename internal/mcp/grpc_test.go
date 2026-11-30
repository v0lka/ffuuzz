package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type mcpSchemaStore struct {
	mu     sync.Mutex
	rows   map[string]model.GRPCSchema
	writes int
}

func (s *mcpSchemaStore) Save(_ context.Context, row *model.GRPCSchema) (*model.GRPCSchema, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	if old, ok := s.rows[row.ID]; ok {
		return &old, false, nil
	}
	s.rows[row.ID] = *row
	return row, true, nil
}
func (s *mcpSchemaStore) GetByID(_ context.Context, id string) (*model.GRPCSchema, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func TestSDKProtoImportCatalogResourceAndIdempotency(t *testing.T) {
	store := &mcpSchemaStore{rows: map[string]model.GRPCSchema{}}
	service := operations.NewEphemeral(operations.Config{GRPCSchemas: store})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	c := client(t, New(service))
	in := protoAction{RequestKey: "schema-import", Files: []grpcschema.Source{{Name: "api.proto", Content: `syntax="proto2"; message E {optional string key=1[default="MCP_PRIVATE_LITERAL"];} service S{rpc Call(E) returns(E);}`}}}
	accepted := output(t, call(t, c, "import_proto", in))
	done := waitOperation(t, c, accepted["id"].(string))
	id := done["resource_id"].(string)
	view := output(t, call(t, c, "get_grpc_schema", grpcSchemaInput{SchemaID: id}))
	if view["method_count"] != float64(1) {
		t.Fatal(view)
	}
	repeated := output(t, call(t, c, "import_proto", in))
	if repeated["id"] != accepted["id"] {
		t.Fatal("retry created new operation", repeated)
	}
	store.mu.Lock()
	writes := store.writes
	store.mu.Unlock()
	if writes != 1 {
		t.Fatal("duplicate work", writes)
	}
	resource, err := c.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "ffuuzz://grpc-schemas/" + id})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal([]any{view, done, resource})
	if strings.Contains(string(encoded), "MCP_PRIVATE_LITERAL") || strings.Contains(string(encoded), "descriptor_set") {
		t.Fatal("source leaked", string(encoded))
	}
	in.Files[0].Content += " "
	if r := call(t, c, "import_proto", in); !r.IsError {
		t.Fatal("idempotency conflict accepted")
	}
	if r := call(t, c, "get_grpc_schema", grpcSchemaInput{SchemaID: id, Limit: 51}); !r.IsError {
		t.Fatal("page limit ignored")
	}
	if r := call(t, c, "import_proto", protoAction{RequestKey: "unsafe", Files: []grpcschema.Source{{Name: "../secret.proto", Content: "secret"}}}); !r.IsError {
		t.Fatal("unsafe path accepted")
	}
}
