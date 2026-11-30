package mcp

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

const unaryHealthProto = `syntax="proto3";package grpc.health.v1;message HealthCheckRequest{string service=1;}message HealthCheckResponse{enum ServingStatus{UNKNOWN=0;SERVING=1;NOT_SERVING=2;SERVICE_UNKNOWN=3;}ServingStatus status=1;}service Health{rpc Check(HealthCheckRequest)returns(HealthCheckResponse);}`

// A real target verifies wire decoding, auth metadata and the absence of retries.
func unaryHealthTarget(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requests := &atomic.Int32{}
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		requests.Add(1)
		md, _ := metadata.FromIncomingContext(ctx)
		if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer LIVE_PRIVATE_GRPC_AUTH" {
			return nil, status.Error(codes.Unauthenticated, "LIVE_PRIVATE_AUTH_ERROR")
		}
		_ = grpc.SetHeader(ctx, metadata.Pairs("x-secret", "LIVE_PRIVATE_GRPC_HEADER"))
		return handler(ctx, req)
	}))
	healthpb.RegisterHealthServer(server, health.NewServer())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(lis) }()
	t.Cleanup(func() { server.Stop(); _ = lis.Close(); <-done })
	return "http://" + lis.Addr().String(), requests
}

func assertUnaryReceipt(t *testing.T, done map[string]any) {
	t.Helper()
	result, ok := done["result"].(map[string]any)
	if !ok || done["status"] != "COMPLETED" || result["status_code"] != float64(5) || result["redacted"] != true || result["stats"].(map[string]any)["messages_sent"] != float64(1) {
		// Unknown service is a normal NOT_FOUND RPC outcome, not a failed job.
		t.Fatal("unexpected unary replay result", done)
	}
	data, _ := json.Marshal(done)
	if strings.Contains(string(data), "LIVE_PRIVATE_") || strings.Contains(string(data), "127.0.0.1") {
		t.Fatal("private replay data leaked", string(data))
	}
}

func TestSDKUnaryReplayRealTargetAndAnnotations(t *testing.T) {
	target, requests := unaryHealthTarget(t)
	store := &mcpSchemaStore{rows: map[string]model.GRPCSchema{}}
	service := operations.NewEphemeral(operations.Config{GRPCSchemas: store, GRPCReplayer: grpcreplay.New(func(context.Context) (func(), error) { return func() {}, nil })})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	schema, err := service.ImportProto(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "health.proto", Content: unaryHealthProto}}})
	if err != nil {
		t.Fatal(err)
	}
	in := operations.GRPCReplayAction{RequestKey: uuid.NewString(), Request: model.GRPCReplayInput{SchemaID: schema.Schema.ID, TargetURL: target, Method: "/grpc.health.v1.Health/Check", RequestJSON: `{"service":"LIVE_PRIVATE_INPUT"}`, Metadata: map[string][]string{"authorization": {"Bearer LIVE_PRIVATE_GRPC_AUTH"}}}}
	first := output(t, call(t, c, "replay_grpc", in))
	assertUnaryReceipt(t, waitOperation(t, c, first["id"].(string)))
	again := output(t, call(t, c, "replay_grpc", in))
	if again["id"] != first["id"] || requests.Load() != 1 {
		t.Fatal("duplicate network call", again, requests.Load())
	}
	in.Request.Method = "/grpc.health.v1.Health/Unknown"
	if !call(t, c, "replay_grpc", in).IsError {
		t.Fatal("conflicting replay accepted")
	}
	in.RequestKey = uuid.NewString()
	if !call(t, c, "replay_grpc", in).IsError {
		t.Fatal("unknown RPC accepted")
	}
	list, err := c.ListTools(context.Background(), &sdk.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "replay_grpc" {
			found = true
			if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Fatal("unsafe replay annotations", tool)
			}
		}
	}
	if !found {
		t.Fatal("replay tool missing")
	}
}
