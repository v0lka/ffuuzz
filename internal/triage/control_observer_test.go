package triage

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type observedReplay struct {
	SessionReplayer
	observations []replayer.ExchangeResult
	scopes       []string
}

func (r *observedReplay) ObserveControlResult(scope string, result replayer.ExchangeResult) {
	r.scopes = append(r.scopes, scope)
	r.observations = append(r.observations, result)
}

// Confirmation controls are observed exactly once, without candidate or preparation pollution.
func TestControlledObservationRolesAndBudget(t *testing.T) {
	for _, kind := range []string{"baseline", "server_error", "timeout", "formal"} {
		t.Run(kind, func(t *testing.T) {
			control, candidate, proof := sequenceCheckFixture(t)
			calls := 0
			rep := &observedReplay{SessionReplayer: &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				r := make([]replayer.ExchangeResult, len(s.Entries))
				for i, ex := range s.Entries {
					r[i] = replayer.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 204, TimeoutMs: 100, DurationMs: 1}
				}
				if len(s.Entries) == 3 {
					last := &r[len(r)-1]
					last.StatusCode = 500
					if kind == "timeout" {
						last.StatusCode = 0
						last.Err = context.DeadlineExceeded
						last.FailurePhase = replayer.PhaseResponseHeaders
					}
				}
				return r, nil
			}}}
			triager := NewTriager()
			var err error
			switch kind {
			case "baseline":
				_, err = triager.CollectFormalBaseline(context.Background(), control, 1, "http://example.test", 100*time.Millisecond, nil, false, rep, zerolog.Nop())
			case "server_error":
				_, _, err = triager.ConfirmServerError(context.Background(), ServerErrorCheck{Candidate: candidate, Control: control, Sequence: proof, ExchangeIndex: 2, HTTPStatus: 500, BaseURL: "http://example.test", Timeout: 100 * time.Millisecond}, rep, zerolog.Nop())
			case "timeout":
				_, _, err = triager.ConfirmTimeout(context.Background(), TimeoutCheck{Candidate: candidate, Control: control, Sequence: proof, ExchangeIndex: 2, Phase: replayer.PhaseResponseHeaders, BaseURL: "http://example.test", Timeout: 100 * time.Millisecond}, rep, zerolog.Nop())
			case "formal":
				_, _, err = triager.ConfirmFormal(context.Background(), FormalCheck{Candidate: candidate, Control: control, Sequence: proof, ExchangeIndex: 2, Type: model.FindingStatusCodeChange, RuleID: "status.changed", Config: model.AnomalyConfig{DetectStatusCodeChanges: true}, BaseURL: "http://example.test", Timeout: 100 * time.Millisecond}, rep, zerolog.Nop())
			}
			expected := 6
			if kind == "baseline" {
				expected = 3
			}
			if err != nil || len(rep.observations) != expected {
				t.Fatal("missing/duplicate controls", kind, err, len(rep.observations), calls)
			}
			for i, r := range rep.observations {
				if r.StatusCode != 204 || len(rep.scopes[i]) != 64 || rep.scopes[i] != rep.scopes[0] {
					t.Fatal("candidate or changing scope sampled")
				}
			}
			r := rep.observations[0]
			r.TimeoutMs++
			observeRestoredControl(context.Background(), rep, control, 1, "http://example.test", 100*time.Millisecond, nil, false, r)
			if len(rep.observations) != expected {
				t.Fatal("wrong-budget measurement accepted")
			}
		})
	}
}
