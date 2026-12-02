package triage

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestMLControlsReplayCleanPrefixWithFreshState(t *testing.T) {
	for _, scenario := range []string{"ready", "wrong_identity", "wrong_timeout", "truncated", "failed_prefix", "partial", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "cancelled" {
				cancel()
			}
			control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/login", Query: "clean=login"}}, {RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "clean=target"}}}}
			contexts := map[*replayer.WorkerContext]bool{}
			calls := 0
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, wc *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				if contexts[wc] || len(wc.Variables) != 0 || len(s.Entries) != 2 || len(rules) != 1 || s.Entries[0].Request.Query != "clean=login" || s.Entries[1].Request.Query != "clean=target" || s.Entries[1].ReplayState == nil || !s.Entries[1].ReplayState.StopRedirect {
					t.Fatal("clean prefix/state/scope lost")
				}
				contexts[wc] = true
				wc.Variables["dirty"] = "value"
				out := make([]replayer.ExchangeResult, 2)
				for i, ex := range s.Entries {
					out[i] = replayer.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 200, TimeoutMs: 1000}
				}
				switch scenario {
				case "wrong_identity":
					out[1].Exchange.RequestID = "other"
				case "wrong_timeout":
					out[1].TimeoutMs = 999
				case "truncated":
					out[1].BodyTruncated = true
				case "failed_prefix":
					out[0].StatusCode = 403
				case "partial":
					out = out[:1]
				}
				return out, nil
			}}
			out, err := CollectMLControls(ctx, control, 1, "http://target.test", time.Second, []replayer.ExtractionRule{{Name: "token"}}, true, rep, zerolog.Nop(), 3)
			if scenario == "ready" {
				if err != nil || len(out) != 3 || calls != 3 {
					t.Fatal(out, err, calls)
				}
			} else if err == nil || len(out) != 0 {
				t.Fatal("invalid controls accepted", err)
			}
			if control.Entries[1].ReplayState != nil {
				t.Fatal("source session mutated")
			}
		})
	}
}

func TestMLControlObservationsHaveWholeFitByteBudget(t *testing.T) {
	control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target"}}}}
	calls := 0
	rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		calls++
		return []replayer.ExchangeResult{{Exchange: s.Entries[0], RequestSent: true, StatusCode: 200, TimeoutMs: 1000, RespBody: make([]byte, 1<<20)}}, nil
	}}
	out, err := CollectMLControls(context.Background(), control, 0, "http://target.test", time.Second, nil, false, rep, zerolog.Nop(), 32)
	if !errors.Is(err, ErrMLControlBytes) || out != nil || calls != 5 {
		t.Fatal("unbounded response reservoir", calls, len(out), err)
	}
}
