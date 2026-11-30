package grpcreplay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	v1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	alpha "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

const streamingProto = `syntax="proto3";package native;message E{string text=1;}service API{rpc Watch(E)returns(stream E);rpc Upload(stream E)returns(E);rpc Chat(stream E)returns(stream E);}`

type listedServices map[string]grpc.ServiceInfo

func (s listedServices) GetServiceInfo() map[string]grpc.ServiceInfo { return s }

// Real HTTP/2 services exercise concurrent flow control without generated stubs.
func streamTarget(t *testing.T, legacy bool) (*model.GRPCSchema, string) {
	t.Helper()
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "native.proto", Content: streamingProto}}})
	if err != nil {
		t.Fatal(err)
	}
	files, method, err := grpcschema.Resolve(schema, "/native.API/Chat")
	if err != nil {
		t.Fatal(err)
	}
	descriptor := method.Input()
	handler := func(_ any, stream grpc.ServerStream) error {
		path, _ := grpc.MethodFromServerStream(stream)
		count := 0
		var last *dynamicpb.Message
		for {
			m := dynamicpb.NewMessage(descriptor)
			err := stream.RecvMsg(m)
			if errors.Is(err, io.EOF) {
				if path == "/native.API/Upload" {
					if last == nil {
						last = dynamicpb.NewMessage(descriptor)
					}
					return stream.SendMsg(last)
				}
				return nil
			}
			if err != nil {
				return err
			}
			last = m
			count++
			text := m.Get(descriptor.Fields().ByName("text")).String()
			if text == "wait" {
				<-stream.Context().Done()
				return status.FromContextError(stream.Context().Err()).Err()
			}
			if text == "fail" {
				return status.Error(codes.Internal, "remote failure")
			}
			_ = stream.SetHeader(metadata.Pairs("x-native", "PRIVATE_HEADER"))
			stream.SetTrailer(metadata.Pairs("trace-bin", "\x00\xff"))
			if path == "/native.API/Watch" {
				n := 3
				if text == "many" {
					n = 40
				}
				for i := 0; i < n; i++ {
					if err := stream.SendMsg(m); err != nil {
						return err
					}
				}
				return nil
			}
			if path == "/native.API/Chat" {
				if err := stream.SendMsg(m); err != nil {
					return err
				}
			}
		}
	}
	server := grpc.NewServer()
	server.RegisterService(&grpc.ServiceDesc{ServiceName: "native.API", HandlerType: (*any)(nil), Metadata: "native.proto", Streams: []grpc.StreamDesc{{StreamName: "Watch", ServerStreams: true, Handler: handler}, {StreamName: "Upload", ClientStreams: true, Handler: handler}, {StreamName: "Chat", ClientStreams: true, ServerStreams: true, Handler: handler}}}, struct{}{})
	options := reflection.ServerOptions{Services: listedServices{"native.API": {Metadata: "native.proto"}}, DescriptorResolver: files}
	if legacy {
		alpha.RegisterServerReflectionServer(server, reflection.NewServer(options))
	} else {
		v1.RegisterServerReflectionServer(server, reflection.NewServerV1(options))
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(lis) }()
	t.Cleanup(func() { server.Stop(); _ = lis.Close(); <-done })
	return schema, "http://" + lis.Addr().String()
}

func TestStreamingReplayAllDirectionsAndCounters(t *testing.T) {
	schema, target := streamTarget(t, false)
	for _, test := range []struct {
		method       string
		inputs, want int
	}{{"Watch", 1, 3}, {"Upload", 3, 1}, {"Chat", 3, 3}} {
		t.Run(test.method, func(t *testing.T) {
			in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: target, Method: "/native.API/" + test.method, Stream: true}
			for range test.inputs {
				in.Messages = append(in.Messages, model.GRPCMessageInput{RequestJSON: `{"text":"seed"}`})
			}
			r, err := New(immediateGate).Replay(context.Background(), schema, in)
			if err != nil || r.Exchange.StatusCode != 0 || r.FailureCode != "" || len(r.Exchange.Responses) != test.want || r.Stats.Attempts != 1 || r.Stats.MessagesSent != test.inputs || r.Stats.MessagesReceived != test.want || r.ResponseDecodeError {
				t.Fatal(r, err)
			}
			if string(r.Exchange.ResponseTrailers["trace-bin"][0]) != "\x00\xff" {
				t.Fatal("binary trailer changed")
			}
			for _, m := range r.Exchange.Responses {
				_, method, _ := grpcschema.Resolve(schema, in.Method)
				decoded := dynamicpb.NewMessage(method.Output())
				if decoded.Descriptor().Fields().ByName(protoreflect.Name("text")) == nil || len(m.Payload) == 0 {
					t.Fatal("response lost")
				}
			}
		})
	}
}

func TestStreamingLimitsCancellationAndAdmission(t *testing.T) {
	schema, target := streamTarget(t, false)
	client := New(immediateGate)
	in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: target, Method: "/native.API/Watch", Stream: true, RequestJSON: `{"text":"many"}`, MaxMessages: 2}
	r, err := client.Replay(context.Background(), schema, in)
	if err != nil || !r.ResponseLimit || r.Exchange.StatusCode != int32(codes.ResourceExhausted) || len(r.Exchange.Responses) != 2 {
		t.Fatal(r, err)
	}
	in.MaxMessages = 0
	in.RequestJSON = `{"text":"seed"}`
	in.MaxTotalBytes = 1
	r, err = client.Replay(context.Background(), schema, in)
	if err != nil || !r.ResponseLimit || len(r.Exchange.Responses) != 0 {
		t.Fatal(r, err)
	}
	in.MaxTotalBytes = 0
	in.RequestJSON = `{"text":"wait"}`
	in.TimeoutMs = 30
	r, err = client.Replay(context.Background(), schema, in)
	if err != nil || r.Exchange.StatusCode != int32(codes.DeadlineExceeded) {
		t.Fatal(r, err)
	}
	in.Stream = false
	if err := client.Check(context.Background(), schema, in); !errors.Is(err, model.ErrGRPCStreaming) {
		t.Fatal(err)
	}
	in.Stream = true
	in.Messages = make([]model.GRPCMessageInput, 33)
	if err := client.Check(context.Background(), schema, in); !errors.Is(err, model.ErrGRPCLimit) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in.Messages = nil
	started := time.Now()
	if _, err := client.Replay(ctx, schema, in); !errors.Is(err, context.Canceled) || time.Since(started) > time.Second {
		t.Fatal("canceled RPC accepted", err)
	}
}

func TestReflectionVersionsAndTrafficAccounting(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "v1", true: "v1alpha"}[legacy], func(t *testing.T) {
			schema, target := streamTarget(t, legacy)
			var calls atomic.Int32
			client := New(func(ctx context.Context) (func(), error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				calls.Add(1)
				return func() {}, nil
			})
			found, err := client.Discover(context.Background(), model.GRPCReplayInput{TargetURL: target})
			want := int32(1)
			if legacy {
				want = 2
			}
			if err != nil || found.Digest != schema.Digest || len(found.Methods) != 3 || calls.Load() != want {
				t.Fatal(found, calls.Load(), err)
			}
			if err := client.CheckDiscovery(model.GRPCReplayInput{TargetURL: target, RequestJSON: `{}`}); !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
		})
	}
}

func TestEmptyClientStreamKeepsItsIdentity(t *testing.T) {
	schema, target := streamTarget(t, false)
	in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: target, Method: "/native.API/Upload", Stream: true, Messages: []model.GRPCMessageInput{}}
	encoded, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var cloned model.GRPCReplayInput
	if err := json.Unmarshal(encoded, &cloned); err != nil || cloned.Messages == nil {
		t.Fatal("explicit empty stream lost", string(encoded), err)
	}
	in.Messages = nil
	defaultInput, _ := json.Marshal(in)
	if string(defaultInput) == string(encoded) {
		t.Fatal("distinct network actions share a fingerprint")
	}
	r, err := New(immediateGate).Replay(context.Background(), schema, cloned)
	if err != nil || r.Exchange.StatusCode != 0 || r.Stats.MessagesSent != 0 || len(r.Exchange.Requests) != 0 || len(r.Exchange.Responses) != 1 {
		t.Fatal(r, err)
	}
}
