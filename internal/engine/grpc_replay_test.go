package engine

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

// Unary replay must compete with the same slots and pacer as HTTP traffic.
func TestGRPCReplaySharesProcessTrafficBudget(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	healthpb.RegisterHealthServer(server, health.NewServer())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(lis) }()
	defer func() { server.Stop(); _ = lis.Close(); <-done }()
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "health.proto", Content: `syntax="proto3";package grpc.health.v1;message HealthCheckRequest{string service=1;}message HealthCheckResponse{enum ServingStatus{UNKNOWN=0;SERVING=1;NOT_SERVING=2;SERVICE_UNKNOWN=3;}ServingStatus status=1;}service Health{rpc Check(HealthCheckRequest)returns(HealthCheckResponse);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop(), WithRuntimeLimits(model.RuntimeLimits{MaxCampaigns: 1, MaxWorkers: 1, RPS: 5}))
	defer e.traffic.global.Close()
	release, err := e.AcquireExternalTraffic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	firstPermitAt := time.Now()
	result := make(chan *model.GRPCReplayResult, 1)
	go func() {
		r, err := grpcreplay.New(e.AcquireExternalTraffic).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + lis.Addr().String(), Method: "/grpc.health.v1.Health/Check"})
		if err != nil {
			t.Error(err)
		}
		result <- r
	}()
	select {
	case <-result:
		t.Fatal("replay bypassed occupied process slot")
	case <-time.After(30 * time.Millisecond):
	}
	release()
	select {
	case r := <-result:
		if r == nil || r.Exchange.StatusCode != 0 || r.Stats.MessagesSent != 1 || r.QueueWaitMs < 25 {
			t.Fatal(r)
		}
		if time.Since(firstPermitAt) < 170*time.Millisecond {
			t.Fatal("gRPC bypassed the shared RPS pacer")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replay did not release queue")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	final, err := e.AcquireExternalTraffic(ctx)
	if err != nil {
		t.Fatal("gRPC leaked process slot", err)
	}
	final()
}
