package grpcflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	grpcmutate "ffuuzz/internal/mutate/grpc"
)

type scheduleTarget struct {
	Replayer
	calls      int
	candidates [][][]byte
}

func (*scheduleTarget) Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error {
	return nil
}

func (r *scheduleTarget) Replay(_ context.Context, _ *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	r.calls++
	if r.calls%3 == 2 {
		var messages [][]byte
		for _, message := range in.Messages {
			payload, err := base64.StdEncoding.DecodeString(*message.PayloadB64)
			if err != nil {
				return nil, err
			}
			messages = append(messages, payload)
		}
		r.candidates = append(r.candidates, messages)
	}
	return &model.GRPCReplayResult{Stats: model.GRPCReplayStats{Attempts: 1}}, nil
}

// Every message must see every selected operator, including equal cycle lengths.
func TestCampaignCoversMessageOperatorPairs(t *testing.T) {
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "schedule.proto", Content: `syntax="proto3";package schedule;message E{string text=1;int32 number=2;}service S{rpc Call(stream E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ messages, operators int }{{2, 2}, {2, 6}, {6, 6}} {
		t.Run(fmt.Sprintf("%dx%d", test.messages, test.operators), func(t *testing.T) {
			operators := []string{"field_removal", "unknown_field"}
			if test.operators == 6 {
				operators = grpcmutate.Operators
			}
			var payloads [][]byte
			for i := range test.messages {
				payloads = append(payloads, []byte{10, 1, byte('a' + i), 16, 7})
			}
			input := model.GRPCCampaignInput{Request: model.GRPCReplayInput{Method: "/schedule.S/Call", Stream: true}, MaxTests: test.messages * test.operators, MaxRPCs: 3 * test.messages * test.operators, RPS: 1000000, ConfirmRuns: 3, Seed: 17, Operators: operators}
			var previous [][][]byte
			for repeat := 0; repeat < 2; repeat++ {
				target := &scheduleTarget{}
				history := &memoryHistory{rows: map[string]model.GRPCObject{}}
				service := New(history, fixedSchema{schema}, target)
				run := &model.GRPCCampaign{ID: "schedule", Status: "RUNNING", CreatedAt: time.Now()}
				service.run(context.Background(), schema, input, payloads, run)
				if err := service.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				if run.Status != "FINISHED" || run.Tests != input.MaxTests || run.CallsIssued != input.MaxRPCs || len(target.candidates) != input.MaxTests {
					t.Fatal("candidate coverage or RPC accounting changed", run, len(target.candidates))
				}
				type pair struct {
					position int
					operator string
				}
				seen := map[pair]bool{}
				for index, candidate := range target.candidates {
					changed := 0
					for position, payload := range candidate {
						if bytes.Equal(payload, payloads[position]) {
							continue
						}
						changed++
						matched := false
						for _, operator := range operators {
							mutation, err := grpcmutate.Generate(schema, input.Request.Method, payloads[position], operator, input.Seed+int64(index))
							if err == nil && bytes.Equal(payload, mutation.Payload) {
								seen[pair{position, operator}] = true
								matched = true
							}
						}
						if !matched {
							t.Fatal("unrecognized candidate", index, position)
						}
					}
					if changed != 1 {
						t.Fatal("candidate changed multiple messages", index, changed)
					}
				}
				for position := range test.messages {
					for _, operator := range operators {
						if !seen[pair{position, operator}] {
							t.Fatal("missing message/operator pair", position, operator)
						}
					}
				}
				if repeat > 0 && !reflect.DeepEqual(previous, target.candidates) {
					t.Fatal("same seed changed the candidate sequence")
				}
				previous = target.candidates
			}
		})
	}
}
