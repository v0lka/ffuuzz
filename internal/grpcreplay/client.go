package grpcreplay

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	// Register the standard compressor for intercepted and replayed native streams.
	_ "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/model"
)

// Acquire is injected from the engine's shared process RPS/concurrency gate.
type Client struct {
	acquire func(context.Context) (func(), error)
}

func New(acquire func(context.Context) (func(), error)) *Client { return &Client{acquire: acquire} }

// Check performs the same local preparation as Replay without network access.
func (c *Client) Check(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) error {
	_, err := prepare(ctx, schema, in)
	return err
}

// Replay preserves binary payloads; streaming requires an explicit opt-in.
func (c *Client) Replay(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	if in.Stream {
		return c.replayStream(ctx, schema, in)
	}
	p, err := prepare(ctx, schema, in)
	if err != nil {
		return nil, err
	}
	if c.acquire == nil {
		return nil, ErrUnavailable
	}
	// Queueing shares the process gate but does not consume the RPC timeout.
	queueCtx, queueCancel := context.WithTimeout(ctx, 60*time.Second)
	defer queueCancel()
	queuedAt := time.Now()
	release, err := c.acquire(queueCtx)
	queueCancel()
	if err != nil {
		return nil, err
	}
	defer release()
	waited := time.Since(queuedAt).Milliseconds()
	timeout := in.TimeoutMs
	if timeout == 0 {
		timeout = 5000
	}
	rpcCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()
	result := &model.GRPCReplayResult{QueueWaitMs: waited, Exchange: model.GRPCExchange{SchemaID: schema.ID, Method: in.Method, StartedAt: time.Now().UTC(), Requests: []model.GRPCMessage{{Payload: p.payload}}, RequestMetadata: map[string][][]byte{}}}
	md := metadata.MD{}
	for name, values := range in.Metadata {
		for _, value := range values {
			data := []byte(value)
			if len(name) > 4 && name[len(name)-4:] == "-bin" {
				data, _ = base64.StdEncoding.DecodeString(value)
			}
			md.Append(name, string(data))
			result.Exchange.RequestMetadata[name] = append(result.Exchange.RequestMetadata[name], data)
		}
	}
	// Replace outgoing metadata rather than inheriting caller credentials.
	rpcCtx = metadata.NewOutgoingContext(rpcCtx, md)
	observer := &callObserver{cancel: cancel}
	creds := insecure.NewCredentials()
	if p.tls != nil {
		creds = credentials.NewTLS(p.tls)
	}
	dialer := &net.Dialer{}
	conn, err := grpc.NewClient("passthrough:///"+p.address,
		grpc.WithTransportCredentials(creds), grpc.WithNoProxy(), grpc.WithDisableServiceConfig(), grpc.WithDisableRetry(),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", p.address)
		}),
		grpc.WithMaxHeaderListSize(MaxHeaderBytes), grpc.WithStatsHandler(observer))
	if err != nil {
		return nil, ErrInvalid
	}
	defer func() { _ = conn.Close() }()
	maxResponse := in.MaxResponseBytes
	if maxResponse == 0 {
		maxResponse = MaxMessageBytes
	}
	started := time.Now()
	// Context commits the first created stream before any message is sent.
	// The observer also rejects transparent retries during stream creation.
	stream, callErr := conn.NewStream(rpcCtx, &grpc.StreamDesc{}, in.Method, grpc.ForceCodec(rawCodec{}), grpc.MaxCallSendMsgSize(MaxMessageBytes), grpc.MaxCallRecvMsgSize(maxResponse), grpc.MaxRetryRPCBufferSize(0), grpc.WaitForReady(false))
	var response []byte
	if callErr == nil {
		_ = stream.Context()
		callErr = stream.SendMsg(&p.payload)
		if callErr == nil || errors.Is(callErr, io.EOF) {
			callErr = stream.RecvMsg(&response)
		}
		headers, _ := stream.Header()
		result.Exchange.ResponseHeaders = copyMetadata(headers)
		result.Exchange.ResponseTrailers = copyMetadata(stream.Trailer())
	}
	result.Exchange.DurationMs = time.Since(started).Milliseconds()
	st := status.Convert(callErr)
	result.ResponseLimit = st.Code() == codes.ResourceExhausted
	result.Exchange.StatusCode = int32(st.Code())
	result.Exchange.StatusMessage = st.Message()
	if details, err := proto.Marshal(st.Proto()); err == nil && len(details) <= MaxHeaderBytes {
		result.Exchange.StatusDetails = details
	}
	result.Stats = observer.snapshot()
	result.FailureStage = failureStage(callErr, result.Stats)
	result.InputIncomplete = result.Stats.MessagesSent < len(result.Exchange.Requests)
	if result.Stats.RetriesRejected > 0 {
		result.FailureCode = "RETRIES_DISABLED"
	} else if callErr != nil {
		result.FailureCode = "RPC_FAILED"
	}
	if result.Stats.MessagesReceived > 0 {
		result.ResponseBytes = len(response)
		result.Exchange.Responses = []model.GRPCMessage{{Payload: response}}
		message := dynamicpb.NewMessage(p.method.Output())
		result.ResponseDecodeError = (proto.UnmarshalOptions{RecursionLimit: 64}).Unmarshal(response, message) != nil
	}
	// A status alone describes an RPC outcome; it is not a vulnerability finding.
	if callErr == nil && result.Stats.MessagesReceived == 0 {
		result.FailureCode = "MISSING_RESPONSE"
		result.Exchange.StatusCode = int32(codes.Internal)
	}
	return result, nil
}

func copyMetadata(md metadata.MD) map[string][][]byte {
	out := make(map[string][][]byte, len(md))
	for name, values := range md {
		for _, value := range values {
			out[name] = append(out[name], []byte(value))
		}
	}
	return out
}

// The SDK bounds the wire message before this codec copies the payload.
// Keeping raw bytes permits later invalid-wire mutations without re-encoding.
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }
func (rawCodec) Marshal(v any) ([]byte, error) {
	data, ok := v.(*[]byte)
	if !ok {
		return nil, ErrInvalid
	}
	return *data, nil
}
func (rawCodec) Unmarshal(data []byte, v any) error {
	out, ok := v.(*[]byte)
	if !ok {
		return ErrInvalid
	}
	*out = append((*out)[:0], data...)
	return nil
}
