package operations

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

// The fake controls admission and completion independently of transport timing.
type grpcRunnerFake struct {
	check func(context.Context) error
	run   func(context.Context) (*model.GRPCReplayResult, error)
}

func (f grpcRunnerFake) Check(ctx context.Context, _ *model.GRPCSchema, _ model.GRPCReplayInput) error {
	if f.check != nil {
		return f.check(ctx)
	}
	return nil
}
func (f grpcRunnerFake) Replay(ctx context.Context, _ *model.GRPCSchema, _ model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	return f.run(ctx)
}

func grpcAction() GRPCReplayAction {
	return GRPCReplayAction{RequestKey: uuid.NewString(), Request: model.GRPCReplayInput{SchemaID: uuid.NewString(), Method: "/p.S/Call", TargetURL: "https://localhost:50051", RequestJSON: `{"text":"PRIVATE_PAYLOAD"}`, Metadata: map[string][]string{"authorization": {"PRIVATE_TOKEN"}}}}
}
func grpcService(in GRPCReplayAction, runner grpcRunnerFake, ledger Ledger) *Service {
	store := &schemaStoreFake{rows: map[string]model.GRPCSchema{in.Request.SchemaID: {ID: in.Request.SchemaID}}}
	return NewEphemeral(Config{GRPCSchemas: store, GRPCReplayer: runner, Ledger: ledger})
}
func awaitGRPCOperation(t *testing.T, s *Service, id string) *Operation {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		o, err := s.Operation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if o.Status == "COMPLETED" || o.Status == "FAILED" {
			return o
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operation did not finish")
	return nil
}

func TestGRPCReplayDeduplicatesAcrossCancellationAndRestart(t *testing.T) {
	in := grpcAction()
	ledger := NewMemoryLedger()
	entered, finish := make(chan struct{}, 1), make(chan struct{})
	var calls atomic.Int32
	s := grpcService(in, grpcRunnerFake{run: func(ctx context.Context) (*model.GRPCReplayResult, error) {
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &model.GRPCReplayResult{Exchange: model.GRPCExchange{SchemaID: in.Request.SchemaID, Method: in.Request.Method, StatusCode: 14, StatusMessage: "PRIVATE_ERROR", StatusDetails: []byte("PRIVATE_DETAILS"), Requests: []model.GRPCMessage{{Payload: []byte("PRIVATE_PAYLOAD")}}, Responses: []model.GRPCMessage{{Payload: []byte("PRIVATE_RESPONSE")}}, ResponseHeaders: map[string][][]byte{"authorization": {[]byte("PRIVATE_HEADER")}}}, FailureCode: "RPC_FAILED", Stats: model.GRPCReplayStats{Attempts: 1}}, nil
	}}, ledger)
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	first, err := s.StartGRPCReplay(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel() // Accepted work belongs to the service, not this request.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			again, err := s.StartGRPCReplay(context.Background(), in)
			if err != nil || again.ID != first.ID {
				t.Error(again, err)
			}
		})
	}
	wg.Wait()
	conflict := in
	conflict.Request.TargetURL = "https://other.example"
	if _, err := s.StartGRPCReplay(context.Background(), conflict); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal(err)
	}
	close(finish)
	done := awaitGRPCOperation(t, s, first.ID)
	var view GRPCReplayView
	if err := json.Unmarshal(done.Result, &view); err != nil || done.Status != "COMPLETED" || view.StatusName != "UNAVAILABLE" || !view.Redacted || view.Stats.Attempts != 1 {
		t.Fatal(done, view, err)
	}
	data, _ := json.Marshal(done)
	if strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "localhost") {
		t.Fatal("private replay data persisted", string(data))
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Existing receipts remain readable even when replay dependencies are absent.
	restarted := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = restarted.Close(context.Background()) }()
	again, err := restarted.StartGRPCReplay(context.Background(), in)
	if err != nil || again.ID != first.ID || again.Status != "COMPLETED" || calls.Load() != 1 {
		t.Fatal(again, calls.Load(), err)
	}
}

func TestGRPCReplayCapacityAndShutdown(t *testing.T) {
	in := grpcAction()
	entered := make(chan struct{}, 4)
	s := grpcService(in, grpcRunnerFake{run: func(ctx context.Context) (*model.GRPCReplayResult, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}, nil)
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for range 4 {
		in.RequestKey = uuid.NewString()
		if _, err := s.StartGRPCReplay(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("work not started")
		}
	}
	in.RequestKey = uuid.NewString()
	extra, err := s.StartGRPCReplay(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, extra.ID); done.Status != "FAILED" || done.ErrorCode != "BUSY" {
		t.Fatal(done)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	in.RequestKey = uuid.NewString()
	if _, err := s.StartGRPCReplay(context.Background(), in); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
}

// Count admission through the ledger port instead of inspecting its private map.
type rejectedReplayLedger struct {
	*MemoryLedger
	claims int
}

func (l *rejectedReplayLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	l.claims++
	return l.MemoryLedger.Claim(ctx, o)
}

func TestGRPCReplayRejectsBeforeAcceptance(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{model.ErrGRPCInput, "INVALID_GRPC_INPUT"}, {model.ErrGRPCSchema, "INVALID_GRPC_METHOD"}, {model.ErrGRPCStreaming, "GRPC_STREAMING_UNSUPPORTED"}, {model.ErrGRPCLimit, "GRPC_LIMIT"}, {model.ErrGRPCTLS, "INVALID_GRPC_TLS"}, {model.ErrGRPCUnavailable, "UNAVAILABLE"},
	} {
		in := grpcAction()
		ledger := &rejectedReplayLedger{MemoryLedger: NewMemoryLedger()}
		s := grpcService(in, grpcRunnerFake{check: func(context.Context) error { return tc.err }, run: func(context.Context) (*model.GRPCReplayResult, error) { t.Error("invalid replay ran"); return nil, nil }}, ledger)
		if _, err := s.StartGRPCReplay(context.Background(), in); PublicError(err).Code != tc.code {
			t.Fatal(err)
		}
		if ledger.claims != 0 {
			t.Fatal("invalid request claimed key")
		}
		_ = s.Close(context.Background())
	}
}
