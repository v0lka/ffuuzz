package grpcreplay

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	grpcanomaly "ffuuzz/internal/anomaly/grpc"
	"ffuuzz/internal/model"
)

type forwardMethod struct{ grpc.ServerTransportStream }

func (forwardMethod) Method() string { return "/native.API/Chat" }

type openInputStream struct {
	grpc.ServerStream
	ctx   context.Context
	reads int
	done  chan struct{}
}

func (s *openInputStream) Context() context.Context   { return s.ctx }
func (*openInputStream) SendHeader(metadata.MD) error { return nil }
func (*openInputStream) SetTrailer(metadata.MD)       {}
func (*openInputStream) SendMsg(any) error            { return nil }
func (s *openInputStream) RecvMsg(message any) error {
	s.reads++
	if s.reads == 1 {
		*message.(*[]byte) = []byte{10, 4, 'f', 'a', 'i', 'l'}
		return nil
	}
	<-s.ctx.Done()
	close(s.done)
	return status.FromContextError(s.ctx.Err()).Err()
}

// A remote error cannot hide that the frontend input was still open.
func TestForwardRemoteFailurePreservesOpenInput(t *testing.T) {
	_, target := streamTarget(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	front := &openInputStream{ctx: grpc.NewContextWithServerTransportStream(ctx, forwardMethod{}), done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		select {
		case <-front.done:
		case <-time.After(time.Second):
			t.Error("frontend receiver did not stop")
		}
	})
	result, err := New(immediateGate).Forward(ctx, model.GRPCReplayInput{TargetURL: target}, front)
	if status.Code(err) != codes.Internal || result == nil || result.Exchange.StatusCode != int32(codes.Internal) || result.FailureCode != "RPC_FAILED" || !result.InputIncomplete || result.FailureStage != model.GRPCFailureAfterSend || result.Stats.MessagesSent != 1 || len(result.Exchange.Requests) != 1 {
		t.Fatal("forwarding lost open input or the remote failure", result, err)
	}
}

func TestRemoteRPCFailureRemainsProtocolAnomaly(t *testing.T) {
	address := startEcho(t, func(context.Context, *dynamicpb.Message) (proto.Message, error) {
		return nil, status.Error(codes.Internal, "remote failure")
	})
	schema := replaySchema(t)
	control := &model.GRPCReplayResult{Stats: model.GRPCReplayStats{Attempts: 1}}
	for _, stream := range []bool{false, true} {
		candidate, err := New(immediateGate).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + address, Method: "/replay.API/Call", RequestJSON: `{"text":"seed"}`, Stream: stream})
		if err != nil {
			t.Fatal(err)
		}
		if candidate.FailureStage != model.GRPCFailureAfterSend || candidate.FailureCode != "RPC_FAILED" || candidate.InputIncomplete {
			t.Fatal("remote failure was classified as unsent input", stream, candidate)
		}
		found := grpcanomaly.Detect(control, candidate)
		if len(found) != 1 || found[0].Kind != "GRPC_STATUS_CHANGE" || found[0].StatusCode != int32(codes.Internal) {
			t.Fatal("remote RPC failure was discarded", found)
		}
	}
}
