package mitm

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"ffuuzz/internal/grpcproxy"
	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
)

type wireCodec struct{}

func (wireCodec) Name() string                  { return "proto" }
func (wireCodec) Marshal(v any) ([]byte, error) { return *v.(*[]byte), nil }
func (wireCodec) Unmarshal(data []byte, v any) error {
	*v.(*[]byte) = append([]byte(nil), data...)
	return nil
}

type trustedForwarder struct {
	client *grpcreplay.Client
	roots  string
}

func (f trustedForwarder) Forward(ctx context.Context, in model.GRPCReplayInput, stream grpc.ServerStream) (*model.GRPCReplayResult, error) {
	in.TLS.RootCAPEM = f.roots
	return f.client.Forward(ctx, in, stream)
}

type capturedRPCs struct {
	mu      sync.Mutex
	results []*model.GRPCReplayResult
	targets []string
	schema  *model.GRPCSchema
}

func (c *capturedRPCs) Record(_ context.Context, target string, r *model.GRPCReplayResult) (*model.GRPCRecording, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results = append(c.results, r)
	c.targets = append(c.targets, target)
	return &model.GRPCRecording{}, nil
}
func (c *capturedRPCs) FindByMethod(context.Context, string) (*model.GRPCSchema, error) {
	return c.schema, nil
}

// A real CONNECT+TLS+HTTP/2 path proves native messages survive all RPC shapes.
func TestNativeGRPCMITMStreamingCaptureAndPinnedTarget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	upstreamCA := testCertStore(t, t.TempDir())
	leaf, err := upstreamCA.GetCertFor("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	upstream := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12})), grpc.ForceServerCodec(wireCodec{}), grpc.UnknownServiceHandler(func(_ any, s grpc.ServerStream) error {
		md, _ := metadata.FromIncomingContext(s.Context())
		if len(md.Get("proxy-authorization")) != 0 || len(md.Get("authorization")) != 1 || md.Get("authorization")[0] != "PRIVATE_AUTH" {
			t.Error("metadata forwarding contract failed")
		}
		path, _ := grpc.MethodFromServerStream(s)
		var last []byte
		_ = s.SetHeader(metadata.Pairs("x-private", "PRIVATE_HEADER"))
		s.SetTrailer(metadata.Pairs("trace-bin", "\x00\xff"))
		for {
			var data []byte
			err := s.RecvMsg(&data)
			if errors.Is(err, io.EOF) {
				if path == "/bridge.S/Upload" {
					return s.SendMsg(&last)
				}
				return nil
			}
			if err != nil {
				return err
			}
			last = data
			if path == "/bridge.S/Watch" {
				count := 3
				if len(data) > 2 && string(data[2:]) == "many" {
					count = 40
				}
				for range count {
					if err := s.SendMsg(&data); err != nil {
						return err
					}
				}
				return nil
			}
			if path == "/bridge.S/Call" {
				return s.SendMsg(&data)
			}
			if path == "/bridge.S/Chat" {
				if err := s.SendMsg(&data); err != nil {
					return err
				}
			}
		}
	}))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = upstream.Serve(lis) }()
	defer func() { upstream.Stop(); _ = lis.Close(); <-done }()
	schema, err := grpcschema.Compile(ctx, grpcschema.Input{Files: []grpcschema.Source{{Name: "bridge.proto", Content: `syntax="proto3";package bridge;message E{string text=1;}service S{rpc Call(E)returns(E);rpc Watch(E)returns(stream E);rpc Upload(stream E)returns(E);rpc Chat(stream E)returns(stream E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	captures := &capturedRPCs{schema: schema}
	capture := recorder.NewDBRecorder(nil, nil, zerolog.Nop()).GRPCRecorder(captures, captures)
	defer func() { _ = capture.Close(context.Background()) }()
	proxyCA := testCertStore(t, t.TempDir())
	forward := trustedForwarder{client: grpcreplay.New(func(context.Context) (func(), error) { return func() {}, nil }), roots: string(upstreamCA.RootCAPEM())}
	p := New(Config{CertStore: proxyCA, Logger: zerolog.Nop(), MaxBodyBytes: 1 << 20, GRPCHandler: func(target string) http.Handler { return grpcproxy.Handler(target, forward, capture) }})
	server := httptest.NewServer(p)
	defer server.Close()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := p.Shutdown(stop); err != nil {
			t.Error(err)
		}
	}()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(proxyCA.RootCAPEM())
	conn, err := grpc.NewClient("passthrough:///different.test:443", grpc.WithNoProxy(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12})), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		dialer := net.Dialer{}
		raw, err := dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err = io.WriteString(raw, "CONNECT "+lis.Addr().String()+" HTTP/1.1\r\nHost: "+lis.Addr().String()+"\r\n\r\n"); err != nil {
			_ = raw.Close()
			return nil, err
		}
		response, err := http.ReadResponse(bufio.NewReader(raw), &http.Request{Method: http.MethodConnect})
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		if response.StatusCode != 200 {
			_ = raw.Close()
			return nil, errors.New("CONNECT rejected")
		}
		_ = raw.SetDeadline(time.Time{})
		return raw, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	callCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "PRIVATE_AUTH", "proxy-authorization", "NEVER_FORWARD"))
	for _, test := range []struct {
		name            string
		client, server  bool
		inputs, outputs int
	}{{"Call", false, false, 1, 1}, {"Watch", false, true, 1, 3}, {"Upload", true, false, 3, 1}, {"Chat", true, true, 3, 3}} {
		t.Run(test.name, func(t *testing.T) {
			stream, err := conn.NewStream(callCtx, &grpc.StreamDesc{ClientStreams: test.client, ServerStreams: test.server}, "/bridge.S/"+test.name, grpc.ForceCodec(wireCodec{}), grpc.UseCompressor("gzip"))
			if err != nil {
				t.Fatal(err)
			}
			for range test.inputs {
				data := []byte{10, 4, 's', 'e', 'e', 'd'}
				if err := stream.SendMsg(&data); err != nil {
					t.Fatal(err)
				}
			}
			if err := stream.CloseSend(); err != nil {
				t.Fatal(err)
			}
			count := 0
			for {
				var data []byte
				err := stream.RecvMsg(&data)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != string([]byte{10, 4, 's', 'e', 'e', 'd'}) {
					t.Fatal("payload changed")
				}
				count++
			}
			if count != test.outputs {
				t.Fatal(count)
			}
		})
	}
	// A local cap cancels the upstream before trailers are read or capture is saved.
	t.Run("ResponseLimit", func(t *testing.T) {
		stream, err := conn.NewStream(callCtx, &grpc.StreamDesc{ServerStreams: true}, "/bridge.S/Watch", grpc.ForceCodec(wireCodec{}))
		if err != nil {
			t.Fatal(err)
		}
		payload := []byte{10, 4, 'm', 'a', 'n', 'y'}
		if err := stream.SendMsg(&payload); err != nil {
			t.Fatal(err)
		}
		if err := stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
		count := 0
		for {
			var data []byte
			err := stream.RecvMsg(&data)
			if err != nil {
				if status.Code(err) != codes.ResourceExhausted {
					t.Fatal(err)
				}
				break
			}
			count++
		}
		if count != 32 {
			t.Fatal("proxy response cap bypassed", count)
		}
	})
	if err := capture.Close(ctx); err != nil {
		t.Fatal(err)
	}
	captures.mu.Lock()
	defer captures.mu.Unlock()
	if len(captures.results) != 5 {
		t.Fatal("capture missing", len(captures.results))
	}
	for i, r := range captures.results {
		if i == 4 {
			if !r.ResponseLimit || r.Exchange.StatusCode != int32(codes.ResourceExhausted) || len(r.Exchange.Responses) != 32 {
				t.Fatal("limited capture mislabeled", r)
			}
			continue
		}
		if captures.targets[i] != "https://"+lis.Addr().String() || r.Exchange.SchemaID != schema.ID || r.Exchange.StatusCode != 0 || r.FailureCode != "" || r.Stats.Attempts != 1 || len(r.Exchange.Requests) == 0 || string(r.Exchange.ResponseTrailers["trace-bin"][0]) != "\x00\xff" {
			t.Fatal("capture incomplete or redirected", r, captures.targets[i])
		}
	}
}
