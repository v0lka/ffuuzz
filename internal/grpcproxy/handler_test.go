package grpcproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// A completed upstream action must not become retryable because capture failed.
type completedForwarder struct {
	calls atomic.Int32
	code  codes.Code
}

func (f *completedForwarder) Forward(_ context.Context, _ model.GRPCReplayInput, stream grpc.ServerStream) (*model.GRPCReplayResult, error) {
	var input []byte
	if err := stream.RecvMsg(&input); err != nil {
		return nil, err
	}
	f.calls.Add(1)
	if err := stream.SendHeader(metadata.Pairs("upstream-header", "retained")); err != nil {
		return nil, err
	}
	stream.SetTrailer(metadata.Pairs("upstream-trailer", "retained"))
	output := []byte("upstream response")
	if err := stream.SendMsg(&output); err != nil {
		return nil, err
	}
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{Method: "/capture.Echo/Call", StatusCode: int32(f.code)}}, status.Error(f.code, "upstream status")
}

type captureFailureRecorder struct {
	err   error
	calls atomic.Int32
}

func (r *captureFailureRecorder) Record(context.Context, string, *model.GRPCReplayResult) (*model.GRPCRecording, error) {
	r.calls.Add(1)
	return nil, r.err
}

func TestCaptureFailurePreservesUpstreamResult(t *testing.T) {
	for name, cause := range map[string]error{"saved": nil, "quota": model.ErrStorageLimit, "storage": errors.New("PRIVATE_STORAGE_DETAIL")} {
		for _, code := range []codes.Code{codes.OK, codes.PermissionDenied} {
			t.Run(name+"/"+code.String(), func(t *testing.T) {
				forwarder, capture := &completedForwarder{code: code}, &captureFailureRecorder{err: cause}
				queue := recorder.NewDBRecorder(nil, nil, zerolog.Nop()).GRPCRecorder(capture, nil)
				defer func() { _ = queue.Close(context.Background()) }()
				server := httptest.NewUnstartedServer(Handler("http://unused.local", forwarder, queue))
				server.EnableHTTP2 = true
				server.StartTLS()
				defer server.Close()
				roots := x509.NewCertPool()
				roots.AddCert(server.Certificate())
				conn, err := grpc.NewClient("passthrough:///"+strings.TrimPrefix(server.URL, "https://"), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				input, output := []byte("request"), []byte(nil)
				var header, trailer metadata.MD
				err = conn.Invoke(ctx, "/capture.Echo/Call", &input, &output, grpc.ForceCodec(codec{}), grpc.Header(&header), grpc.Trailer(&trailer))
				if closeErr := queue.Close(ctx); closeErr != nil {
					t.Fatal(closeErr)
				}
				if status.Code(err) != code || string(output) != "upstream response" || forwarder.calls.Load() != 1 || capture.calls.Load() != 1 {
					t.Fatalf("status=%v response=%q forward=%d capture=%d", err, output, forwarder.calls.Load(), capture.calls.Load())
				}
				if strings.Join(header.Get("upstream-header"), "") != "retained" || strings.Join(trailer.Get("upstream-trailer"), "") != "retained" {
					t.Fatal("upstream metadata was lost", header, trailer)
				}
			})
		}
	}
}
