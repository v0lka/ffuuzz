package grpcreplay

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/model"
)

func TestUnaryRejectsUnsafeInputBeforeTraffic(t *testing.T) {
	schema := replaySchema(t)
	base := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "https://localhost:50051", Method: "/replay.API/Call"}
	var gates atomic.Int32
	client := New(func(context.Context) (func(), error) { gates.Add(1); return func() {}, nil })
	for _, u := range []string{"dns:///remote", "unix:///tmp/socket", "ftp://host", "https://user:pass@host", "https://host/a", "https://host?token=private", "https://host#fragment", "http://host:", "http://host:0", "http://host:65536", "http://host%2fother", "https://host\\other", "http://host/../"} {
		in := base
		in.TargetURL = u
		if _, err := client.Replay(context.Background(), schema, in); err == nil {
			t.Fatal("unsafe target accepted", u)
		}
	}
	for _, change := range []func(*model.GRPCReplayInput){
		func(in *model.GRPCReplayInput) { in.Method = "/replay.API/Watch" },
		func(in *model.GRPCReplayInput) { in.Method = "/replay.API/Missing" },
		func(in *model.GRPCReplayInput) { in.RequestJSON = `{"unknown":"PRIVATE_JSON"}` },
		func(in *model.GRPCReplayInput) { in.RequestJSON = strings.Repeat(" ", MaxRequestJSONBytes+1) },
		func(in *model.GRPCReplayInput) { v := "!!!PRIVATE_BINARY"; in.PayloadB64 = &v },
		func(in *model.GRPCReplayInput) {
			v := base64.StdEncoding.EncodeToString(make([]byte, MaxMessageBytes+1))
			in.PayloadB64 = &v
		},
		func(in *model.GRPCReplayInput) { v := ""; in.PayloadB64 = &v; in.RequestJSON = "{}" },
		func(in *model.GRPCReplayInput) {
			in.Metadata = map[string][]string{"authorization": {"Bearer private\r\ninject"}}
		},
		func(in *model.GRPCReplayInput) { in.Metadata = map[string][]string{"grpc-timeout": {"100H"}} },
		func(in *model.GRPCReplayInput) {
			in.Metadata = map[string][]string{"proxy-authorization": {"PRIVATE_PROXY"}}
		},
		func(in *model.GRPCReplayInput) { in.Metadata = map[string][]string{"x-private": {"x\x00"}} },
		func(in *model.GRPCReplayInput) { in.Metadata = map[string][]string{"trace-bin": {"not base64"}} },
		func(in *model.GRPCReplayInput) {
			in.Metadata = map[string][]string{"huge": {strings.Repeat("x", MaxMetadataBytes+1)}}
		},
		func(in *model.GRPCReplayInput) { in.TimeoutMs = 30001 },
		func(in *model.GRPCReplayInput) { in.MaxResponseBytes = MaxMessageBytes + 1 },
		func(in *model.GRPCReplayInput) { in.TLS.RootCAPEM = "PRIVATE_INVALID_CA" },
		func(in *model.GRPCReplayInput) { in.TLS.ClientKeyPEM = "PRIVATE_KEY" },
		func(in *model.GRPCReplayInput) {
			in.TargetURL = "http://localhost:50051"
			in.TLS.RootCAPEM = "PRIVATE_CA"
		},
	} {
		in := base
		change(&in)
		if _, err := client.Replay(context.Background(), schema, in); err == nil {
			t.Fatal("unsafe input accepted", in.Method)
		}
	}
	if gates.Load() != 0 {
		t.Fatal("invalid input consumed traffic permits", gates.Load())
	}
	if _, err := New(nil).Replay(context.Background(), schema, base); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing gate was bypassed", err)
	}
}

func TestUnaryDoesNotFollowRedirectOrProxy(t *testing.T) {
	var redirected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer other.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	t.Setenv("HTTP_PROXY", other.URL)
	t.Setenv("HTTPS_PROXY", other.URL)
	t.Setenv("ALL_PROXY", other.URL)
	t.Setenv("NO_PROXY", "")
	schema := replaySchema(t)
	r, err := New(immediateGate).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: source.URL, Method: "/replay.API/Call", TimeoutMs: 200})
	if err != nil || r.Exchange.StatusCode == 0 || redirected.Load() != 0 {
		t.Fatal("redirect/proxy widened target", r, redirected.Load(), err)
	}
	// A normal gRPC destination also ignores proxy environment configuration.
	target := startEcho(t, func(_ context.Context, m *dynamicpb.Message) (proto.Message, error) { return m, nil })
	if r, err := New(immediateGate).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call"}); err != nil || r.Exchange.StatusCode != 0 || redirected.Load() != 0 {
		t.Fatal(r, err)
	}
}

func TestUnaryCallerCancellationReachesTarget(t *testing.T) {
	entered, stopped := make(chan struct{}), make(chan struct{})
	target := startEcho(t, func(ctx context.Context, _ *dynamicpb.Message) (proto.Message, error) {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})
	schema := replaySchema(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan *model.GRPCReplayResult, 1)
	go func() {
		r, _ := New(immediateGate).Replay(ctx, schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call"})
		result <- r
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("target not called")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("target did not receive cancellation")
	}
	select {
	case r := <-result:
		if r == nil || r.Exchange.StatusCode != int32(codes.Canceled) {
			t.Fatal(r)
		}
	case <-time.After(time.Second):
		t.Fatal("replay did not finish")
	}
}

// Malformed wire responses remain research evidence without becoming findings.
type malformedCodec struct{}

func (malformedCodec) Name() string                { return "proto" }
func (malformedCodec) Marshal(any) ([]byte, error) { return []byte{0xff}, nil }
func (malformedCodec) Unmarshal(data []byte, v any) error {
	return proto.Unmarshal(data, v.(proto.Message))
}

func TestUnaryReportsSchemaDecodeFailure(t *testing.T) {
	target := startEcho(t, func(_ context.Context, m *dynamicpb.Message) (proto.Message, error) { return m, nil }, grpc.ForceServerCodec(malformedCodec{}))
	schema := replaySchema(t)
	r, err := New(immediateGate).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call"})
	if err != nil || r.Exchange.StatusCode != 0 || !r.ResponseDecodeError || r.ResponseBytes != 1 {
		t.Fatal(r, err)
	}
}
