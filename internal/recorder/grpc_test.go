package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type grpcRecordingFunc func(context.Context, string, *model.GRPCReplayResult) (*model.GRPCRecording, error)

func (f grpcRecordingFunc) Record(ctx context.Context, target string, result *model.GRPCReplayResult) (*model.GRPCRecording, error) {
	return f(ctx, target, result)
}

func TestGRPCCaptureSharesHTTPDiagnosticsWithoutExposingSecrets(t *testing.T) {
	var logs bytes.Buffer
	rec := NewDBRecorder(&mockRecordingInserter{findOrAppendFn: func(context.Context, model.RecordingSession) (string, bool, error) { return "recording", false, nil }}, nil, zerolog.New(&logs))
	if err := rec.Record(&TxRecord{Method: "GET", URL: "http://example.test/"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, cause := range []error{nil, model.ErrStorageLimit, context.DeadlineExceeded, context.Canceled, errors.New("PRIVATE_DB_TOKEN")} {
		rpc := rec.GRPCRecorder(grpcRecordingFunc(func(context.Context, string, *model.GRPCReplayResult) (*model.GRPCRecording, error) {
			calls++
			s := rec.CaptureStatus()
			if s.Attempted != s.Saved+s.Failed+s.InFlight || s.InFlight != 1 {
				t.Error("capture accounting lost an accepted write")
			}
			return &model.GRPCRecording{ID: "recording"}, cause
		}), nil)
		if err := rpc.Submit("https://PRIVATE_TARGET", &model.GRPCReplayResult{}); err != nil {
			t.Fatal(err)
		}
		if err := rpc.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	rpc := rec.GRPCRecorder(nil, nil)
	if err := rpc.Submit("https://PRIVATE_TARGET", nil); !errors.Is(err, model.ErrGRPCInput) {
		t.Fatal("nil capture was accepted", err)
	}
	if err := rpc.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := rec.CaptureStatus()
	if s.Attempted != 7 || s.Saved != 2 || s.Failed != 5 || s.InFlight != 0 || calls != 5 || s.Failures.StorageLimit != 1 || s.Failures.WriteTimeout != 1 || s.Failures.Canceled != 1 || s.Failures.WriteError != 1 || s.Failures.InvalidRecord != 1 {
		t.Fatal("native RPC capture losses were hidden", s, calls)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data)+logs.String(), "PRIVATE_") {
		t.Fatal("capture diagnostics contain secrets")
	}
}
