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
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/model"
)

// Connection construction is shared by replay, forwarding and reflection.
func openProxyConnection(address string, tlsInput model.GRPCReplayTLS, secure bool, observer *callObserver, skipVerify bool) (*grpc.ClientConn, error) {
	tlsConfig, err := prepareTLS(secure, tlsInput)
	if err != nil {
		return nil, err
	}
	creds := insecure.NewCredentials()
	if tlsConfig != nil {
		// Only the native proxy inherits the explicit local upstream TLS exception.
		tlsConfig.InsecureSkipVerify = skipVerify //nolint:gosec // opt-in composition policy
		creds = credentials.NewTLS(tlsConfig)
	}
	dialer := &net.Dialer{}
	return grpc.NewClient("passthrough:///"+address, grpc.WithTransportCredentials(creds), grpc.WithNoProxy(), grpc.WithDisableServiceConfig(), grpc.WithDisableRetry(), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return dialer.DialContext(ctx, "tcp", address) }), grpc.WithMaxHeaderListSize(MaxHeaderBytes), grpc.WithStatsHandler(observer))
}

func outgoing(ctx context.Context, in map[string][]string) context.Context {
	md := metadata.MD{}
	for key, values := range in {
		for _, value := range values {
			if len(key) > 4 && key[len(key)-4:] == "-bin" {
				data, _ := base64.StdEncoding.DecodeString(value)
				value = string(data)
			}
			md.Append(key, value)
		}
	}
	return metadata.NewOutgoingContext(ctx, md)
}

// One permit covers one RPC, including every message in its finite stream.
func (c *Client) begin(ctx context.Context, in model.GRPCReplayInput) (context.Context, context.CancelFunc, func(), int64, *grpc.ClientConn, *callObserver, error) {
	return c.beginWithPolicy(ctx, in, ProxyPolicy{})
}

func (c *Client) beginWithPolicy(ctx context.Context, in model.GRPCReplayInput, policy ProxyPolicy) (context.Context, context.CancelFunc, func(), int64, *grpc.ClientConn, *callObserver, error) {
	if c.acquire == nil {
		return nil, nil, nil, 0, nil, nil, ErrUnavailable
	}
	queued := time.Now()
	q, cancelQueue := context.WithTimeout(ctx, 60*time.Second)
	release, err := c.acquire(q)
	cancelQueue()
	if err != nil {
		return nil, nil, nil, 0, nil, nil, err
	}
	timeout := in.TimeoutMs
	if timeout == 0 {
		timeout = 5000
	}
	duration := time.Duration(timeout) * time.Millisecond
	if policy.Timeout > 0 {
		duration = policy.Timeout
	}
	rpc, cancel := context.WithTimeout(ctx, duration)
	observer := &callObserver{cancel: cancel}
	address, secure, err := target(in.TargetURL)
	if err != nil {
		cancel()
		release()
		return nil, nil, nil, 0, nil, nil, err
	}
	conn, err := openProxyConnection(address, in.TLS, secure, observer, policy.TLSSkipVerify)
	if err != nil {
		cancel()
		release()
		return nil, nil, nil, 0, nil, nil, err
	}
	return outgoing(rpc, in.Metadata), cancel, release, time.Since(queued).Milliseconds(), conn, observer, nil
}

func (c *Client) replayStream(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	p, err := prepare(ctx, schema, in)
	if err != nil {
		return nil, err
	}
	rpc, cancel, release, waited, conn, observer, err := c.begin(ctx, in)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer release()
	defer func() { _ = conn.Close() }()
	r := &model.GRPCReplayResult{QueueWaitMs: waited, Exchange: model.GRPCExchange{SchemaID: schema.ID, Method: in.Method, StartedAt: time.Now().UTC(), RequestMetadata: copyMetadata(metadataFrom(rpc))}}
	r.Exchange.ClientStreaming = p.method.IsStreamingClient()
	r.Exchange.ServerStreaming = p.method.IsStreamingServer()
	for _, payload := range p.payloads {
		r.Exchange.Requests = append(r.Exchange.Requests, model.GRPCMessage{Payload: payload})
	}
	maxSize := in.MaxResponseBytes
	if maxSize == 0 {
		maxSize = MaxMessageBytes
	}
	maxCount := in.MaxMessages
	if maxCount == 0 {
		maxCount = 32
	}
	maxTotal := in.MaxTotalBytes
	if maxTotal == 0 {
		maxTotal = 4 << 20
	}
	started := time.Now()
	stream, callErr := conn.NewStream(rpc, &grpc.StreamDesc{ClientStreams: p.method.IsStreamingClient(), ServerStreams: p.method.IsStreamingServer()}, in.Method, grpc.ForceCodec(rawCodec{}), grpc.MaxCallSendMsgSize(MaxMessageBytes), grpc.MaxCallRecvMsgSize(maxSize), grpc.MaxRetryRPCBufferSize(0), grpc.WaitForReady(false))
	if callErr == nil {
		_ = stream.Context()
		// Independent send/receive loops avoid deadlock on bidirectional flow control.
		sent := make(chan error, 1)
		go func() {
			for i := range p.payloads {
				if err := stream.SendMsg(&p.payloads[i]); err != nil {
					sent <- err
					return
				}
			}
			sent <- stream.CloseSend()
		}()
		terminal := false
		for {
			var payload []byte
			callErr = stream.RecvMsg(&payload)
			if callErr != nil {
				terminal = true
				if errors.Is(callErr, io.EOF) {
					callErr = nil
				}
				break
			}
			if len(r.Exchange.Responses) >= maxCount || r.ResponseBytes+len(payload) > maxTotal {
				r.ResponseLimit = true
				callErr = status.Error(codes.ResourceExhausted, "response stream limit reached")
				cancel()
				break
			}
			r.ResponseBytes += len(payload)
			r.Exchange.Responses = append(r.Exchange.Responses, model.GRPCMessage{Payload: payload})
			if (proto.UnmarshalOptions{RecursionLimit: 64}).Unmarshal(payload, dynamicpb.NewMessage(p.method.Output())) != nil {
				r.ResponseDecodeError = true
			}
		}
		// Terminal receive cancels any sender still blocked by the peer.
		cancel()
		if !terminal {
			drainCanceled(stream)
		}
		sendErr := <-sent
		if callErr == nil && sendErr != nil && !errors.Is(sendErr, io.EOF) && status.Code(sendErr) != codes.Canceled {
			callErr = sendErr
		}
		headers, _ := stream.Header()
		r.Exchange.ResponseHeaders = copyMetadata(headers)
		r.Exchange.ResponseTrailers = copyMetadata(stream.Trailer())
	}
	finishResult(r, callErr, observer, time.Since(started))
	return r, nil
}

// Trailer is safe only after RecvMsg reports terminal completion, even on cancel.
func drainCanceled(stream grpc.ClientStream) {
	for {
		var discarded []byte
		if stream.RecvMsg(&discarded) != nil {
			return
		}
	}
}

func metadataFrom(ctx context.Context) metadata.MD {
	md, _ := metadata.FromOutgoingContext(ctx)
	return md
}
func finishResult(r *model.GRPCReplayResult, err error, o *callObserver, elapsed time.Duration) {
	st := status.Convert(err)
	// Resource exhaustion is conservatively incomplete, including SDK receive caps.
	if st.Code() == codes.ResourceExhausted {
		r.ResponseLimit = true
	}
	r.Exchange.StatusCode = int32(st.Code())
	r.Exchange.StatusMessage = st.Message()
	r.Exchange.DurationMs = elapsed.Milliseconds()
	r.Stats = o.snapshot()
	r.FailureStage = failureStage(err, r.Stats)
	if r.Stats.MessagesSent < len(r.Exchange.Requests) {
		// Preserve incomplete input independently of the primary RPC failure.
		r.InputIncomplete = true
		r.Exchange.Requests = r.Exchange.Requests[:max(0, r.Stats.MessagesSent)]
	}
	if details, e := proto.Marshal(st.Proto()); e == nil && len(details) <= MaxHeaderBytes {
		r.Exchange.StatusDetails = details
	}
	if r.Stats.RetriesRejected > 0 {
		r.FailureCode = "RETRIES_DISABLED"
	} else if r.ResponseLimit {
		r.FailureCode = "RESPONSE_LIMIT"
	} else if err != nil {
		r.FailureCode = "RPC_FAILED"
	} else if r.InputIncomplete {
		r.FailureCode = "INPUT_INTERRUPTED"
	}
}
