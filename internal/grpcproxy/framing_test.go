package grpcproxy

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/model"
	"google.golang.org/grpc"
)

type framingForwarder struct {
	client *grpcreplay.Client
	err    error
}

func (f *framingForwarder) Forward(ctx context.Context, in model.GRPCReplayInput, stream grpc.ServerStream) (*model.GRPCReplayResult, error) {
	result, err := f.client.Forward(ctx, in, stream)
	f.err = err
	return result, err
}

// HTTP/2 framing is not user metadata and must not block an otherwise valid call.
func TestContentLengthReachesForwardAdmission(t *testing.T) {
	for _, withLength := range []bool{false, true} {
		calls := 0
		gateErr := errors.New("test admission reached")
		forward := &framingForwarder{client: grpcreplay.New(func(context.Context) (func(), error) {
			calls++
			return nil, gateErr
		})}
		request := httptest.NewRequest("POST", "http://proxy.test/test.S/Call", bytes.NewReader([]byte{0, 0, 0, 0, 0}))
		request.Proto, request.ProtoMajor, request.ProtoMinor = "HTTP/2.0", 2, 0
		request.Header.Set("Content-Type", "application/grpc")
		request.Header.Set("Te", "trailers")
		if withLength {
			request.Header.Set("Content-Length", "5")
		}
		Handler("http://target.test", forward, nil).ServeHTTP(httptest.NewRecorder(), request)
		if !errors.Is(forward.err, gateErr) || calls != 1 {
			t.Fatalf("framing rejected before admission: length=%v calls=%d err=%v", withLength, calls, forward.err)
		}
	}
}
