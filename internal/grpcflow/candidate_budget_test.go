package grpcflow

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"google.golang.org/protobuf/encoding/protowire"
)

type boundedCandidateTarget struct {
	client *grpcreplay.Client
	calls  int
}

func (r *boundedCandidateTarget) Check(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) error {
	return r.client.Check(ctx, schema, in)
}
func (r *boundedCandidateTarget) Payloads(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) ([][]byte, error) {
	return r.client.Payloads(ctx, schema, in)
}
func (r *boundedCandidateTarget) Replay(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	r.calls++
	if err := r.Check(ctx, schema, in); err != nil {
		return nil, err
	}
	return &model.GRPCReplayResult{Stats: model.GRPCReplayStats{Attempts: 1}}, nil
}

// A locally oversized mutation spends neither control traffic nor campaign health.
func TestOversizedStreamCandidateSkippedBeforeControl(t *testing.T) {
	ctx := context.Background()
	schema, err := grpcschema.Compile(ctx, grpcschema.Input{Files: []grpcschema.Source{{Name: "budget.proto", Content: `syntax="proto3";package budget;message E{bytes blob=1;}service S{rpc Call(stream E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	payload := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), make([]byte, (128<<10)-4))
	if len(payload) != 128<<10 {
		t.Fatal("unexpected fixture length", len(payload))
	}
	request := model.GRPCReplayInput{Stream: true, SchemaID: schema.ID, Method: "/budget.S/Call", TargetURL: "http://target.test"}
	for range 32 {
		encoded := base64.StdEncoding.EncodeToString(payload)
		request.Messages = append(request.Messages, model.GRPCMessageInput{PayloadB64: &encoded})
	}
	target := &boundedCandidateTarget{client: grpcreplay.New(nil)}
	// Wire-corruption operators remain valid input to the raw-binary replay path.
	if err := target.Check(ctx, schema, binaryInput(request, [][]byte{{0xff}})); err != nil {
		t.Fatal("preflight rejected intentional malformed protobuf", err)
	}
	payloads, err := target.Payloads(ctx, schema, request)
	if err != nil {
		t.Fatal("valid seed rejected", err)
	}
	service := New(&memoryHistory{rows: map[string]model.GRPCObject{}}, fixedSchema{schema}, target)
	defer func() { _ = service.Close(ctx) }()
	input := model.GRPCCampaignInput{Request: request, MaxTests: 1, MaxRPCs: 20, RPS: 1000000, ConfirmRuns: 3, Operators: []string{"unknown_field"}}
	run := &model.GRPCCampaign{ID: "candidate-budget", Status: "RUNNING", CreatedAt: time.Now()}
	service.run(ctx, schema, input, payloads, run)
	if run.Status != "FINISHED" || run.CompletionReason != model.RunTestLimit || run.Tests != 1 || run.CallsIssued != 0 || target.calls != 0 {
		t.Fatal("oversized candidate affected campaign or emitted traffic", run, target.calls)
	}
}
