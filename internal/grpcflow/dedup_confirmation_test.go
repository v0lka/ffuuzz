package grpcflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	grpcmutate "ffuuzz/internal/mutate/grpc"
)

// The first payload can fail once while a different payload fails consistently.
type confirmationTarget struct {
	seed, unstable []byte
	calls          map[string]int
}

func (*confirmationTarget) Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error {
	return nil
}

func (r *confirmationTarget) Payloads(context.Context, *model.GRPCSchema, model.GRPCReplayInput) ([][]byte, error) {
	return [][]byte{r.seed}, nil
}

func (r *confirmationTarget) Replay(_ context.Context, _ *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	payload, _ := base64.StdEncoding.DecodeString(*in.PayloadB64)
	key := string(payload)
	r.calls[key]++
	code := int32(0)
	if !bytes.Equal(payload, r.seed) && (!bytes.Equal(payload, r.unstable) || r.calls[key] == 1) {
		code = 13
	}
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{StatusCode: code}, Stats: model.GRPCReplayStats{Attempts: 1}}, nil
}

func TestCampaignDeduplicatesOnlyPublishedConfirmations(t *testing.T) {
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "confirmation.proto", Content: `syntax="proto3";package probe;message E{int32 n=1;}service S{rpc Call(E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	seed := []byte{8, 7}
	var randomSeed int64
	var first, second []byte
	for randomSeed = 1; randomSeed < 100; randomSeed++ {
		a, err := grpcmutate.Generate(schema, "/probe.S/Call", seed, "numeric_boundary", randomSeed)
		if err != nil {
			t.Fatal(err)
		}
		b, err := grpcmutate.Generate(schema, "/probe.S/Call", seed, "numeric_boundary", randomSeed+1)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a.Payload, b.Payload) {
			first, second = a.Payload, b.Payload
			break
		}
	}
	if first == nil || second == nil {
		t.Fatal("no distinct candidates")
	}
	for _, unstable := range []bool{true, false} {
		name := "confirmed_duplicate"
		if unstable {
			name = "unstable_then_confirmed"
		}
		t.Run(name, func(t *testing.T) {
			target := &confirmationTarget{seed: seed, calls: map[string]int{}}
			if unstable {
				target.unstable = first
			}
			history := &memoryHistory{rows: map[string]model.GRPCObject{}}
			service := New(history, fixedSchema{schema}, target)
			defer func() {
				if err := service.Close(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			input := model.GRPCCampaignInput{Request: model.GRPCReplayInput{Method: "/probe.S/Call"}, MaxTests: 2, MaxRPCs: 50, RPS: 1000000, ConfirmRuns: 3, Operators: []string{"numeric_boundary"}, Seed: randomSeed}
			run := &model.GRPCCampaign{ID: "confirmation", Status: "RUNNING", CreatedAt: time.Now()}
			service.run(context.Background(), schema, input, [][]byte{seed}, run)
			wantCalls := 1
			if unstable {
				wantCalls = 4
			}
			if run.Status != "FINISHED" || run.Findings != 1 || target.calls[string(second)] != wantCalls {
				t.Fatalf("status=%s findings=%d second candidate calls=%d, want %d", run.Status, run.Findings, target.calls[string(second)], wantCalls)
			}
		})
	}
}
