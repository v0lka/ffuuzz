package grpcreplay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

const replayProto = `syntax="proto3"; package replay; message Echo { string text=1; int64 number=2; } service API { rpc Call(Echo)returns(Echo); rpc Watch(Echo)returns(stream Echo); }`

func replaySchema(t *testing.T) *model.GRPCSchema {
	t.Helper()
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: replayProto}}})
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// A dynamic local service proves replay needs neither protoc nor generated stubs.
func startEcho(t *testing.T, callback func(context.Context, *dynamicpb.Message) (proto.Message, error), options ...grpc.ServerOption) string {
	t.Helper()
	schema := replaySchema(t)
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(schema.DescriptorSet, &set); err != nil {
		t.Fatal(err)
	}
	files, err := protodesc.NewFiles(&set)
	if err != nil {
		t.Fatal(err)
	}
	d, err := files.FindDescriptorByName("replay.Echo")
	if err != nil {
		t.Fatal(err)
	}
	desc := d.(protoreflect.MessageDescriptor)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer(options...)
	s.RegisterService(&grpc.ServiceDesc{ServiceName: "replay.API", HandlerType: (*any)(nil), Methods: []grpc.MethodDesc{{MethodName: "Call", Handler: func(_ any, ctx context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		message := dynamicpb.NewMessage(desc)
		if err := decode(message); err != nil {
			return nil, err
		}
		return callback(ctx, message)
	}}}}, struct{}{})
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(l) }()
	t.Cleanup(func() { s.Stop(); _ = l.Close(); <-done })
	return l.Addr().String()
}

func immediateGate(context.Context) (func(), error) { return func() {}, nil }

func TestUnaryReplayWireMetadataAndCounters(t *testing.T) {
	var calls atomic.Int32
	target := startEcho(t, func(ctx context.Context, m *dynamicpb.Message) (proto.Message, error) {
		calls.Add(1)
		md, _ := metadata.FromIncomingContext(ctx)
		if len(md.Get("x-inherited")) != 0 {
			t.Error("caller metadata leaked into target request")
		}
		if md.Get("authorization")[0] != "Bearer PRIVATE_TOKEN" || md.Get("trace-bin")[0] != "\x00\xff" {
			t.Error("metadata changed", md)
		}
		if m.Get(m.Descriptor().Fields().ByName("number")).Int() != math.MaxInt64 {
			t.Error("protobuf integer lost precision")
		}
		if calls.Load() == 2 && string(m.GetUnknown()) != string([]byte{0x98, 0x06, 0x01}) {
			t.Error("raw replay changed unknown wire fields")
		}
		if err := grpc.SendHeader(ctx, metadata.Pairs("x-private", "PRIVATE_HEADER")); err != nil {
			t.Error(err)
		}
		_ = grpc.SetTrailer(ctx, metadata.Pairs("x-trailer", "PRIVATE_TRAILER"))
		return m, nil
	})
	var gates, releases atomic.Int32
	client := New(func(ctx context.Context) (func(), error) { gates.Add(1); return func() { releases.Add(1) }, ctx.Err() })
	schema := replaySchema(t)
	in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call", RequestJSON: `{"text":"exact","number":"9223372036854775807"}`, Metadata: map[string][]string{"authorization": {"Bearer PRIVATE_TOKEN"}, "trace-bin": {base64.StdEncoding.EncodeToString([]byte{0, 255})}}}
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("x-inherited", "must-not-leak"))
	r, err := client.Replay(ctx, schema, in)
	if err != nil || r.Exchange.StatusCode != 0 || r.ResponseDecodeError || r.ResponseBytes == 0 || r.FailureCode != "" {
		t.Fatal(r, err)
	}
	if calls.Load() != 1 || gates.Load() != 1 || releases.Load() != 1 || r.Stats.Attempts != 1 || r.Stats.HeadersSent != 1 || r.Stats.MessagesSent != 1 || r.Stats.MessagesReceived != 1 {
		t.Fatal("wrong call/accounting", calls.Load(), gates.Load(), releases.Load(), r.Stats)
	}
	if string(r.Exchange.ResponseHeaders["x-private"][0]) != "PRIVATE_HEADER" || string(r.Exchange.ResponseTrailers["x-trailer"][0]) != "PRIVATE_TRAILER" {
		t.Fatal("raw evidence lost")
	}
	// Protobuf field order is unspecified; compare decoded values, not encoding order.
	p, err := prepare(ctx, schema, in)
	if err != nil {
		t.Fatal(err)
	}
	request, response := dynamicpb.NewMessage(p.method.Input()), dynamicpb.NewMessage(p.method.Output())
	if err := proto.Unmarshal(r.Exchange.Requests[0].Payload, request); err != nil {
		t.Fatal(err)
	}
	if err := proto.Unmarshal(r.Exchange.Responses[0].Payload, response); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(request, response) {
		t.Fatal("protobuf values changed")
	}
	// Replay exact binary input without transforming unknown protobuf fields.
	encoded := base64.StdEncoding.EncodeToString(append(r.Exchange.Requests[0].Payload, 0x98, 0x06, 0x01))
	in.RequestJSON = ""
	in.PayloadB64 = &encoded
	want, _ := base64.StdEncoding.DecodeString(encoded)
	if r, err := client.Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode != 0 || string(r.Exchange.Requests[0].Payload) != string(want) {
		t.Fatal(r, err)
	}
}

func TestUnaryReplayQueueTimeoutCancellationAndSize(t *testing.T) {
	schema := replaySchema(t)
	var calls atomic.Int32
	target := startEcho(t, func(ctx context.Context, m *dynamicpb.Message) (proto.Message, error) {
		calls.Add(1)
		if m.Get(m.Descriptor().Fields().ByName("text")).String() == "wait" {
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return wrapperspb.String(strings.Repeat("x", 256)), nil
	})
	in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call", TimeoutMs: 100}
	slowGate := New(func(ctx context.Context) (func(), error) {
		select {
		case <-time.After(150 * time.Millisecond):
			return func() {}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if r, err := slowGate.Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode != 0 || r.QueueWaitMs < 100 {
		t.Fatal("queue consumed call deadline", r, err)
	}
	in.RequestJSON = `{"text":"wait"}`
	if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode != int32(codes.DeadlineExceeded) {
		t.Fatal("deadline not enforced", r, err)
	}
	in.RequestJSON = ""
	in.MaxResponseBytes = 32
	if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode != int32(codes.ResourceExhausted) || len(r.Exchange.Responses) > 0 {
		t.Fatal("response limit bypassed", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := calls.Load()
	if _, err := New(immediateGate).Replay(ctx, schema, in); !errors.Is(err, context.Canceled) || calls.Load() != before {
		t.Fatal("canceled request sent", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := slowGate.Replay(ctx, schema, in); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != before {
		t.Fatal("canceled queue sent RPC", err)
	}
}

func TestUnaryReplayNoApplicationRetry(t *testing.T) {
	var calls atomic.Int32
	target := startEcho(t, func(context.Context, *dynamicpb.Message) (proto.Message, error) {
		calls.Add(1)
		return nil, status.Error(codes.Unavailable, "PRIVATE_REMOTE_ERROR")
	})
	schema := replaySchema(t)
	r, err := New(immediateGate).Replay(context.Background(), schema, model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://" + target, Method: "/replay.API/Call"})
	if err != nil || r.Exchange.StatusCode != int32(codes.Unavailable) || calls.Load() != 1 || r.Stats.Attempts != 1 || r.Exchange.StatusMessage != "PRIVATE_REMOTE_ERROR" {
		t.Fatal(r, calls.Load(), err)
	}
	// The SDK hook cancels a pre-commit transparent retry before transport use.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := &callObserver{cancel: cancel}
	observer.TagRPC(ctx, &stats.RPCTagInfo{})
	retry := observer.TagRPC(ctx, &stats.RPCTagInfo{})
	if ctx.Err() == nil || retry.Err() == nil || observer.snapshot().RetriesRejected != 1 {
		t.Fatal("transparent retry allowed")
	}
}

func replayCertificate(t *testing.T) (tls.Certificate, string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "local gRPC test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	return cert, certPEM, keyPEM
}

func TestUnaryReplayTLSAndMutualTLS(t *testing.T) {
	cert, certPEM, keyPEM := replayCertificate(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(certPEM))
	schema := replaySchema(t)
	for _, mutual := range []bool{false, true} {
		t.Run(map[bool]string{false: "TLS", true: "mTLS"}[mutual], func(t *testing.T) {
			cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
			if mutual {
				cfg.ClientAuth = tls.RequireAndVerifyClientCert
				cfg.ClientCAs = roots
			}
			target := startEcho(t, func(_ context.Context, m *dynamicpb.Message) (proto.Message, error) { return m, nil }, grpc.Creds(credentials.NewTLS(cfg)))
			in := model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "https://" + target, Method: "/replay.API/Call", TimeoutMs: 1000}
			if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode == 0 {
				t.Fatal("untrusted certificate accepted", r, err)
			}
			in.TLS.RootCAPEM = certPEM
			if mutual {
				if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode == 0 {
					t.Fatal("mTLS accepted a missing client certificate", r, err)
				}
				in.TLS.ClientCertPEM = certPEM
				in.TLS.ClientKeyPEM = keyPEM
			}
			if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode != 0 {
				t.Fatal("valid TLS failed", r, err)
			}
			in.TargetURL = strings.Replace(in.TargetURL, "127.0.0.1", "localhost", 1)
			if r, err := New(immediateGate).Replay(context.Background(), schema, in); err != nil || r.Exchange.StatusCode == 0 {
				t.Fatal("TLS hostname verification bypassed", r, err)
			}
		})
	}
}
