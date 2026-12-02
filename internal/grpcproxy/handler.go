// Package grpcproxy bridges intercepted HTTP/2 requests to native RPC streams.
package grpcproxy

import (
	"context"
	"net/http"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	// Compressor registration belongs to this HTTP/2 boundary as well as replay.
	_ "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/status"

	"ffuuzz/internal/model"
)

type Forwarder interface {
	Forward(context.Context, model.GRPCReplayInput, grpc.ServerStream) (*model.GRPCReplayResult, error)
}
type Recorder interface {
	Submit(string, *model.GRPCReplayResult) error
}

// The CONNECT authority supplied by MITM is fixed for this handler's lifetime.
func Handler(target string, forwarder Forwarder, recorder Recorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server := grpc.NewServer(grpc.ForceServerCodec(codec{}), grpc.MaxRecvMsgSize(1<<20), grpc.MaxSendMsgSize(1<<20), grpc.MaxHeaderListSize(32<<10), grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			result, err := forwarder.Forward(stream.Context(), model.GRPCReplayInput{TargetURL: target}, stream)
			if result != nil && recorder != nil {
				// Transfer capture ownership without delaying the final RPC status.
				// The bounded recorder accounts for rejected and failed captures.
				_ = recorder.Submit(target, result)
			}
			if err != nil {
				if _, ok := status.FromError(err); !ok {
					return status.Error(codes.Unavailable, "gRPC forwarding failed")
				}
			}
			return err
		}))
		defer server.Stop()
		server.ServeHTTP(w, r)
	})
}

// The gRPC server enforces message limits before copying each unframed payload.
type codec struct{}

func (codec) Name() string { return "proto" }
func (codec) Marshal(v any) ([]byte, error) {
	data, ok := v.(*[]byte)
	if !ok {
		return nil, status.Error(codes.Internal, "invalid proxy message")
	}
	return *data, nil
}
func (codec) Unmarshal(data []byte, v any) error {
	out, ok := v.(*[]byte)
	if !ok {
		return status.Error(codes.Internal, "invalid proxy message")
	}
	*out = append((*out)[:0], data...)
	return nil
}
