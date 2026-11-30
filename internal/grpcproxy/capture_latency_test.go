package grpcproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

type blockedCapture struct{ entered, release chan struct{} }

func (w *blockedCapture) Record(ctx context.Context, _ string, _ *model.GRPCReplayResult) (*model.GRPCRecording, error) {
	close(w.entered)
	select {
	case <-w.release:
		return &model.GRPCRecording{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A real client receives terminal OK while the capture writer is still blocked.
func TestSlowCapturePreservesCompletedRPC(t *testing.T) {
	writer := &blockedCapture{entered: make(chan struct{}), release: make(chan struct{})}
	queue := recorder.NewDBRecorder(nil, nil, zerolog.Nop()).GRPCRecorder(writer, nil)
	defer func() { close(writer.release); _ = queue.Close(context.Background()) }()
	forwarder := &completedForwarder{code: codes.OK}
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	input, output := []byte("request"), []byte(nil)
	err = conn.Invoke(ctx, "/capture.Echo/Call", &input, &output, grpc.ForceCodec(codec{}))
	if status.Code(err) != codes.OK || forwarder.calls.Load() != 1 || string(output) != "upstream response" {
		t.Fatal("capture changed RPC result", err, string(output))
	}
	select {
	case <-writer.entered:
	case <-ctx.Done():
		t.Fatal("capture did not reach persistence")
	}
}
