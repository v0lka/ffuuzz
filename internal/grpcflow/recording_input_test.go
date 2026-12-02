package grpcflow

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
)

func TestRecordingInputCompletenessIsIndependentOfRPCFailure(t *testing.T) {
	for _, test := range []struct {
		name       string
		messages   int
		incomplete bool
		failure    string
		want       bool
	}{
		{"unsent", 0, true, "RPC_FAILED", true},
		{"partial", 1, true, "RPC_FAILED", true},
		{"complete-remote-error", 1, false, "RPC_FAILED", false},
		{"complete-empty-stream", 0, false, "RPC_FAILED", false},
		{"legacy-interruption", 1, false, "INPUT_INTERRUPTED", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _, target, input := fixture(t)
			result := &model.GRPCReplayResult{InputIncomplete: test.incomplete, FailureCode: test.failure, Exchange: model.GRPCExchange{SchemaID: input.Request.SchemaID, Method: input.Request.Method, StatusCode: 13, ClientStreaming: true}}
			for range test.messages {
				result.Exchange.Requests = append(result.Exchange.Requests, model.GRPCMessage{Payload: []byte{}})
			}
			record, err := s.Record(context.Background(), input.Request.TargetURL, result)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := s.Recording(context.Background(), record.ID)
			if err != nil || saved.Incomplete != test.want || saved.RequestCount != test.messages || saved.Exchange.StatusCode != 13 {
				t.Fatal("capture completeness or status lost", saved, err)
			}
			if test.want {
				input.RecordingID = record.ID
				if err := s.Check(context.Background(), input); !errors.Is(err, model.ErrGRPCInput) || target.calls.Load() != 0 {
					t.Fatal("incomplete recording accepted as a campaign seed", err)
				}
			}
		})
	}
}
