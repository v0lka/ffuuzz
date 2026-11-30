package grpcreplay

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"ffuuzz/internal/model"
)

// Forward relays an unknown method in both directions without HTTP/1 conversion.
func (c *Client) Forward(ctx context.Context, in model.GRPCReplayInput, front grpc.ServerStream) (*model.GRPCReplayResult, error) {
	return c.forward(ctx, in, front, ProxyPolicy{})
}

// Proxy settings are trusted composition inputs, never fields accepted from REST/MCP.
type ProxyPolicy struct {
	Timeout       time.Duration
	TLSSkipVerify bool
}
type ProxyForwarder struct {
	client *Client
	policy ProxyPolicy
}

func (c *Client) ProxyForwarder(policy ProxyPolicy) *ProxyForwarder {
	return &ProxyForwarder{client: c, policy: policy}
}
func (f *ProxyForwarder) Forward(ctx context.Context, in model.GRPCReplayInput, front grpc.ServerStream) (*model.GRPCReplayResult, error) {
	return f.client.forward(ctx, in, front, f.policy)
}

func (c *Client) forward(ctx context.Context, in model.GRPCReplayInput, front grpc.ServerStream, policy ProxyPolicy) (*model.GRPCReplayResult, error) {
	method, ok := grpc.MethodFromServerStream(front)
	if !ok {
		return nil, ErrInvalid
	}
	in.Method = method
	in.Metadata = map[string][]string{}
	md, _ := metadata.FromIncomingContext(front.Context())
	for key, values := range md {
		if strings.HasPrefix(key, ":") || strings.HasPrefix(key, "grpc-") {
			continue
		}
		switch key {
		case "user-agent", "content-type", "content-length", "te", "connection", "host", "proxy-authorization":
			continue
		}
		for _, value := range values {
			if strings.HasSuffix(key, "-bin") {
				value = base64.StdEncoding.EncodeToString([]byte(value))
			}
			in.Metadata[key] = append(in.Metadata[key], value)
		}
	}
	if err := Validate(in); err != nil {
		return nil, err
	}
	rpc, cancel, release, waited, conn, observer, err := c.beginWithPolicy(ctx, in, policy)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer release()
	defer func() { _ = conn.Close() }()
	r := &model.GRPCReplayResult{QueueWaitMs: waited, InputIncomplete: true, Exchange: model.GRPCExchange{Method: method, StartedAt: time.Now().UTC(), ClientStreaming: true, ServerStreaming: true, RequestMetadata: copyMetadata(metadataFrom(rpc))}}
	started := time.Now()
	up, callErr := conn.NewStream(rpc, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, method, grpc.ForceCodec(rawCodec{}), grpc.MaxCallSendMsgSize(MaxMessageBytes), grpc.MaxCallRecvMsgSize(MaxMessageBytes), grpc.MaxRetryRPCBufferSize(0))
	if callErr == nil {
		_ = up.Context()
		var mu sync.Mutex
		var requests []model.GRPCMessage
		var inputErr error
		inputComplete := false
		// The frontend transport cancels a blocked receiver when this handler returns.
		go func() {
			total := 0
			for {
				var data []byte
				err := front.RecvMsg(&data)
				if errors.Is(err, io.EOF) {
					closed := up.CloseSend() == nil
					mu.Lock()
					inputComplete = closed
					mu.Unlock()
					return
				}
				if err == nil {
					total += len(data)
					if total > 4<<20 || len(requests) >= 32 {
						err = status.Error(codes.ResourceExhausted, "request stream limit reached")
					}
				}
				if err == nil {
					mu.Lock()
					requests = append(requests, model.GRPCMessage{Payload: data})
					mu.Unlock()
					err = up.SendMsg(&data)
				}
				// Sender EOF means the peer finished; receive owns its final status.
				if errors.Is(err, io.EOF) {
					return
				}
				if err != nil {
					mu.Lock()
					inputErr = err
					mu.Unlock()
					cancel()
					return
				}
			}
		}()
		headers, _ := up.Header()
		r.Exchange.ResponseHeaders = copyMetadata(headers)
		if len(headers) > 0 {
			callErr = front.SendHeader(headers)
		}
		terminal := false
		for callErr == nil {
			var data []byte
			callErr = up.RecvMsg(&data)
			if callErr != nil {
				terminal = true
				if errors.Is(callErr, io.EOF) {
					callErr = nil
				}
				break
			}
			if len(r.Exchange.Responses) >= 32 || r.ResponseBytes+len(data) > 4<<20 {
				r.ResponseLimit = true
				callErr = status.Error(codes.ResourceExhausted, "response stream limit reached")
				break
			}
			r.ResponseBytes += len(data)
			r.Exchange.Responses = append(r.Exchange.Responses, model.GRPCMessage{Payload: data})
			callErr = front.SendMsg(&data)
		}
		cancel()
		if !terminal {
			drainCanceled(up)
		}
		r.Exchange.ResponseTrailers = copyMetadata(up.Trailer())
		front.SetTrailer(up.Trailer())
		mu.Lock()
		r.Exchange.Requests = append([]model.GRPCMessage(nil), requests...)
		r.InputIncomplete = !inputComplete
		if inputErr != nil && status.Code(inputErr) != codes.Canceled {
			callErr = inputErr
			if status.Code(inputErr) == codes.ResourceExhausted {
				r.ResponseLimit = true
			}
		}
		mu.Unlock()
	}
	finishResult(r, callErr, observer, time.Since(started))
	return r, callErr
}
