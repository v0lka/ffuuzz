package grpcreplay

import (
	"context"
	"sync"

	"google.golang.org/grpc/stats"

	"ffuuzz/internal/model"
)

// One observer belongs to one call. Payloads and metadata are never logged.
type callObserver struct {
	mu       sync.Mutex
	counters model.GRPCReplayStats
	cancel   context.CancelFunc
}

// Reject a transparent retry before its transport can send another request.
func (o *callObserver) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.counters.Attempts > 0 {
		o.counters.RetriesRejected++
		o.cancel()
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	o.counters.Attempts++
	return ctx
}
func (o *callObserver) HandleRPC(_ context.Context, s stats.RPCStats) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch s.(type) {
	case *stats.OutHeader:
		o.counters.HeadersSent++
	case *stats.OutPayload:
		o.counters.MessagesSent++
	case *stats.InHeader:
		o.counters.HeadersReceived++
	case *stats.InPayload:
		o.counters.MessagesReceived++
	}
}
func (o *callObserver) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (o *callObserver) HandleConn(context.Context, stats.ConnStats)                       {}
func (o *callObserver) snapshot() model.GRPCReplayStats {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.counters
}

func failureStage(err error, counters model.GRPCReplayStats) model.GRPCFailureStage {
	if err == nil {
		return ""
	}
	if counters.HeadersSent == 0 && counters.MessagesSent == 0 && counters.HeadersReceived == 0 && counters.MessagesReceived == 0 {
		return model.GRPCFailureBeforeSend
	}
	return model.GRPCFailureAfterSend
}
