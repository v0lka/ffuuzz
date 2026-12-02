package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

type detailFlow struct {
	GRPCFlow
	recording *model.GRPCRecording
	finding   *model.GRPCFinding
}

func (f detailFlow) Recording(context.Context, string) (*model.GRPCRecording, error) {
	return f.recording, nil
}
func (f detailFlow) Finding(context.Context, string) (*model.GRPCFinding, error) {
	return f.finding, nil
}

// Explicit raw inspection and automatic summaries have independent privacy contracts.
func TestGRPCDetailPrivacyWireDecodeAndLimits(t *testing.T) {
	ctx := context.Background()
	schema, err := grpcschema.Compile(ctx, grpcschema.Input{Files: []grpcschema.Source{{Name: "view.proto", Content: `syntax="proto3"; package view; import "google/protobuf/struct.proto"; message E { string text=1; map<string,string> labels=2; repeated E children=3; google.protobuf.Struct attributes=4; } service S { rpc Call(E) returns(E); }`}}})
	if err != nil {
		t.Fatal(err)
	}
	_, method, err := grpcschema.Resolve(schema, "/view.S/Call")
	if err != nil {
		t.Fatal(err)
	}
	message := dynamicpb.NewMessage(method.Input())
	if err := protojson.Unmarshal([]byte(`{"text":"PRIVATE_VALUE","labels":{"PRIVATE_KEY":"PRIVATE_MAP"},"children":[{"text":"PRIVATE_CHILD"}],"attributes":{"PRIVATE_DYNAMIC_KEY":{"nested":"PRIVATE_STRUCT_VALUE"}}}`), message); err != nil {
		t.Fatal(err)
	}
	wire, _ := proto.Marshal(message)
	id := uuid.NewString()
	recording := &model.GRPCRecording{ID: id, Exchange: model.GRPCExchange{SchemaID: schema.ID, Method: "/view.S/Call", RequestMetadata: map[string][][]byte{"authorization": {[]byte("PRIVATE_AUTH")}}, ResponseTrailers: map[string][][]byte{"private-bin": {{0xff, 0x00}}}, Requests: []model.GRPCMessage{{Payload: wire}}, Responses: []model.GRPCMessage{{Payload: wire}}, StatusMessage: "PRIVATE_STATUS"}}
	finding := &model.GRPCFinding{ID: id, Evidence: recording.Exchange, EvidenceTruncated: true}
	service := NewEphemeral(Config{GRPCSchemas: &schemaStoreFake{rows: map[string]model.GRPCSchema{schema.ID: *schema}}, GRPCFlow: detailFlow{recording: recording, finding: finding}})
	defer func() { _ = service.Close(ctx) }()
	for _, kind := range []string{"recording", "finding"} {
		for _, raw := range []bool{false, true} {
			view, err := service.GRPCDetail(ctx, kind, id, raw)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(view)
			if view.Redacted == raw || strings.Contains(string(data), "PRIVATE_") != raw || view.Exchange.Requests[0].Unavailable != "" || view.Exchange.Requests[0].JSON == nil {
				t.Fatal("privacy/decode contract", string(data))
			}
			if raw && view.Exchange.ResponseTrailers["private-bin"][0] != "/wA=" {
				t.Fatal("binary metadata corrupted")
			}
		}
	}
	if len(recording.Exchange.Requests[0].Payload) != len(wire) {
		t.Fatal("stored evidence mutated")
	}
	// Different absence reasons prevent invented JSON for incomplete native evidence.
	for _, tc := range []struct {
		message model.GRPCMessage
		reason  string
	}{{model.GRPCMessage{Payload: []byte{0xff}}, "invalid_protobuf"}, {model.GRPCMessage{Payload: wire, Truncated: true}, "incomplete_message"}, {model.GRPCMessage{Payload: make([]byte, (128<<10)+1)}, "message_limit"}} {
		recording.Exchange.Requests = []model.GRPCMessage{tc.message}
		view, err := service.GRPCDetail(ctx, "recording", id, false)
		if err != nil || view.Exchange.Requests[0].Unavailable != tc.reason {
			t.Fatal(tc.reason, err, view)
		}
	}
	recording.Exchange.SchemaID = ""
	recording.Exchange.Requests = make([]model.GRPCMessage, 32)
	view, err := service.GRPCDetail(ctx, "recording", id, false)
	if err != nil || len(view.Exchange.Requests) != 8 || !view.Exchange.Truncated || view.Exchange.Requests[0].Unavailable != "schema_unavailable" {
		t.Fatal("missing schema or stream limit", err)
	}
	if _, err := service.GRPCDetail(ctx, "recording", "bad", true); PublicError(err).Code != "INVALID_ID" {
		t.Fatal(err)
	}
	if _, err := service.GRPCDetail(ctx, "campaign", id, true); PublicError(err).Code != "INVALID_KIND" {
		t.Fatal(err)
	}
}
