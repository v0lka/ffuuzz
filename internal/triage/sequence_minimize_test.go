package triage

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

// A repeated cleanup retains its creation and both DELETE occurrences after reduction.
func TestSequenceMinimizationRebuildsProofAndFinalConfirmation(t *testing.T) {
	for _, scenario := range []string{"accepted", "final_failure", "canceled", "unhealthy_control", "budget"} {
		t.Run(scenario, func(t *testing.T) {
			control, _, _ := sequenceCheckFixture(t)
			extra := model.Exchange{RequestID: "health", Request: model.RequestData{Method: "GET", Path: "/health"}, ReplayState: &model.ReplayState{Step: "independent"}}
			control.Entries = append(control.Entries[:1], append([]model.Exchange{extra}, control.Entries[1:]...)...)
			proof := &model.SequenceCriterion{Operator: "replay_cleanup", Producer: 0, Consumer: 2, ControlIndex: 2, Order: []int{0, 1, 2, 2}}
			entries, err := stateful.BuildSequence(control.Entries, *proof)
			if err != nil {
				t.Fatal(err)
			}
			candidate := control
			candidate.Entries = entries
			candidate.EntryCount = len(entries)
			control.EntryCount = len(control.Entries)
			original := cloneControlledSession(candidate)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				if scenario == "canceled" && calls == 19 {
					cancel()
					return nil, context.Canceled
				}
				results := make([]replayer.ExchangeResult, len(s.Entries))
				deletes := 0
				for i, ex := range s.Entries {
					results[i] = replayer.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 204, TimeoutMs: 1000, DurationMs: 1}
					if ex.Request.Method == "DELETE" {
						deletes++
						if deletes == 2 {
							results[i].StatusCode = 500
						}
					}
				}
				if scenario == "unhealthy_control" && deletes == 1 {
					results[len(results)-1].StatusCode = 503
				}
				if scenario == "final_failure" && calls >= 19 && deletes == 2 {
					results[len(results)-1].StatusCode = 204
				}
				return results, nil
			}}
			options := MinimizeOptions{}
			if scenario == "budget" {
				options.MaxChecks = 3
			}
			r, err := NewTriager().MinimizeControlled(ctx, ControlledCheck{FormalCheck: FormalCheck{Candidate: candidate, Control: control, ExchangeIndex: 3, Sequence: proof, Type: model.FindingServerError, Timeout: time.Second, Runs: 1}, HTTPStatus: 500}, options, rep, zerolog.Nop())
			if scenario == "canceled" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if scenario != "unhealthy_control" && err != nil {
				t.Fatal(err)
			}
			if scenario == "accepted" || scenario == "budget" {
				if !r.Info.Changed || r.Info.Checks != 3 || r.Info.ServerErrorEvidence == nil || len(r.Check.Candidate.Entries) != 3 || r.Check.Sequence.Consumer != 1 || r.Check.ExchangeIndex != 2 || !reflect.DeepEqual(r.Info.KeptOriginalIndices, []int{0, 2, 3}) {
					t.Fatalf("invalid reduced proof: %+v", r)
				}
				if _, err := stateful.ValidateSequencePair(r.Check.Control.Entries, r.Check.Candidate.Entries, r.Check.ExchangeIndex, r.Check.Sequence); err != nil {
					t.Fatal("saved artifact cannot reproduce", err)
				}
			} else if r.Info.Changed || !reflect.DeepEqual(r.Check.Candidate, original) {
				t.Fatal("failed search published partial reduction", scenario, r.Info)
			}
			if scenario == "final_failure" && (r.Info.Verdict != "final_check_failed" || r.Info.Checks != 3 || calls != 27) {
				t.Fatal("reserved final confirmation was not exercised", r.Info, calls)
			}
			if proof.Consumer != 2 || !reflect.DeepEqual(candidate, original) {
				t.Fatal("search mutated original evidence")
			}
		})
	}
}
