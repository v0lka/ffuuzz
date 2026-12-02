package grpcreplay

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	grpcanomaly "ffuuzz/internal/anomaly/grpc"
	"ffuuzz/internal/model"
)

func TestFinalizationPreservesIncompleteInputAndRPCOutcome(t *testing.T) {
	for _, test := range []struct {
		name       string
		requests   int
		sent       int
		incomplete bool
		code       codes.Code
		want       bool
		failure    string
	}{
		{"unsent", 2, 0, false, codes.Unavailable, true, "RPC_FAILED"},
		{"partial", 2, 1, false, codes.Internal, true, "RPC_FAILED"},
		{"open-proxy-input", 1, 1, true, codes.Internal, true, "RPC_FAILED"},
		{"unread-proxy-input", 0, 0, true, codes.Unavailable, true, "RPC_FAILED"},
		{"complete-remote-error", 2, 2, false, codes.Internal, false, "RPC_FAILED"},
		{"partial-success", 2, 1, false, codes.OK, true, "INPUT_INTERRUPTED"},
		{"empty-stream", 0, 0, false, codes.OK, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := &model.GRPCReplayResult{InputIncomplete: test.incomplete}
			for range test.requests {
				result.Exchange.Requests = append(result.Exchange.Requests, model.GRPCMessage{Payload: []byte{1}})
			}
			observer := &callObserver{counters: model.GRPCReplayStats{Attempts: 1, MessagesSent: test.sent}}
			finishResult(result, status.Error(test.code, "outcome"), observer, time.Millisecond)
			if result.InputIncomplete != test.want || result.FailureCode != test.failure || result.Exchange.StatusCode != int32(test.code) || len(result.Exchange.Requests) != test.sent {
				t.Fatal("input completeness overwrote the RPC outcome", result)
			}
		})
	}
}

func TestReplayDialFailureHasNoProtocolAnomaly(t *testing.T) {
	schema := replaySchema(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	control := &model.GRPCReplayResult{Stats: model.GRPCReplayStats{Attempts: 1}, Exchange: model.GRPCExchange{ServerStreaming: true, Responses: []model.GRPCMessage{{Payload: []byte{}}}}}
	for _, stream := range []bool{false, true} {
		input := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + address, Method: "/replay.API/Call", Stream: stream, RequestJSON: `{"text":"seed"}`, TimeoutMs: 1000}
		candidate, err := New(immediateGate).Replay(context.Background(), schema, input)
		if err != nil {
			t.Fatal(err)
		}
		if candidate.Exchange.StatusCode != int32(codes.Unavailable) || candidate.Stats.Attempts != 1 || candidate.Stats.HeadersSent != 0 || candidate.Stats.MessagesSent != 0 || candidate.FailureCode != "RPC_FAILED" || candidate.FailureStage != model.GRPCFailureBeforeSend || !candidate.InputIncomplete {
			t.Fatal("dial failure was not classified before send", stream, candidate)
		}
		if found := grpcanomaly.Detect(control, candidate); len(found) != 0 {
			t.Fatal("dial failure became an anomaly", found)
		}
		if stream && len(candidate.Exchange.Requests) != 0 {
			t.Fatal("unsent stream entered replay evidence", candidate.Exchange.Requests)
		}
	}
}
