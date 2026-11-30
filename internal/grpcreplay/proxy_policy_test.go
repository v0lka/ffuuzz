package grpcreplay

import (
	"context"
	"crypto/tls"
	"ffuuzz/internal/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
	"testing"
	"time"
)

// Proxy-only trust exceptions cannot leak into standalone replay using the same client.
func TestProxyUpstreamPolicyIsExplicitAndScoped(t *testing.T) {
	cert, _, _ := replayCertificate(t)
	address := startEcho(t, func(_ context.Context, m *dynamicpb.Message) (proto.Message, error) { return m, nil }, grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})))
	client := New(immediateGate)
	in := model.GRPCReplayInput{TargetURL: "https://" + address, Method: "/replay.API/Call", TimeoutMs: 30000}
	for _, skip := range []bool{true, false} {
		rpc, cancel, release, _, conn, _, err := client.beginWithPolicy(context.Background(), in, ProxyPolicy{Timeout: 100 * time.Millisecond, TLSSkipVerify: skip})
		if err != nil {
			t.Fatal(err)
		}
		deadline, ok := rpc.Deadline()
		if !ok || time.Until(deadline) > 100*time.Millisecond {
			t.Fatal("configured upstream timeout ignored")
		}
		input, output := []byte{}, []byte(nil)
		err = conn.Invoke(rpc, in.Method, &input, &output, grpc.ForceCodec(rawCodec{}))
		cancel()
		release()
		_ = conn.Close()
		if skip && err != nil || !skip && err == nil {
			t.Fatal("TLS policy mismatch", skip, err)
		}
	}
	schema := replaySchema(t)
	in.SchemaID = schema.ID
	result, err := client.Replay(context.Background(), schema, in)
	if err != nil || result.FailureCode == "" {
		t.Fatal("proxy TLS exception leaked into replay", result, err)
	}
}
