package triage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// Interrupted comparisons retain completed runs and stop before the next replay.
func TestControlledConfirmationPartialProgress(t *testing.T) {
	for _, kind := range []string{"timeout", "server_error"} {
		for _, failure := range []string{"replay_error", "cancelled"} {
			for _, failAt := range []int{1, 2, 3, 5, 6, 9} {
				t.Run(fmt.Sprintf("%s/%s/attempt_%d", kind, failure, failAt), func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					cause := errors.New("replay interrupted")
					if failure == "cancelled" {
						cause = context.Canceled
					}
					calls := 0
					rep := &mockReplayer{replayFn: func(_ context.Context, session model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
						calls++
						candidate := session.Entries[1].Request.Query == "trigger"
						if candidate != ((calls-1)%3 == 1) {
							t.Fatal("control/candidate/control replay order changed")
						}
						if calls == failAt {
							if failure == "replay_error" {
								return nil, cause
							}
							cancel()
						}
						r := replayer.ExchangeResult{Exchange: session.Entries[1], RequestSent: true, StatusCode: 200, TimeoutMs: 100}
						if candidate {
							if kind == "timeout" {
								r.Err, r.FailurePhase = context.DeadlineExceeded, replayer.PhaseResponseHeaders
							} else {
								r.StatusCode = 500
							}
						}
						return []replayer.ExchangeResult{{Exchange: session.Entries[0]}, r}, nil
					}}
					var confirmed bool
					var evidence any
					var err error
					if kind == "timeout" {
						confirmed, evidence, err = NewTriager().ConfirmTimeout(ctx, timeoutTestCheck(), rep, zerolog.Nop())
					} else {
						confirmed, evidence, err = NewTriager().ConfirmServerError(ctx, serverErrorTestCheck(), rep, zerolog.Nop())
					}
					if confirmed || !errors.Is(err, cause) || calls != failAt {
						t.Fatalf("interruption changed: confirmed=%v calls=%d err=%v", confirmed, calls, err)
					}
					data, err := json.Marshal(evidence)
					if err != nil {
						t.Fatal(err)
					}
					var progress struct {
						Verdict   string `json:"verdict"`
						Completed int    `json:"completed_runs"`
						Healthy   int    `json:"healthy_control_pairs"`
						Matched   int    `json:"matched_runs"`
						Samples   []struct {
							Run  int    `json:"run"`
							Role string `json:"role"`
						} `json:"samples"`
					}
					if err := json.Unmarshal(data, &progress); err != nil {
						t.Fatal(err)
					}
					completed := (failAt - 1) / 3
					if progress.Verdict != "incomplete" || progress.Completed != completed || progress.Healthy != completed || progress.Matched != completed || len(progress.Samples) != failAt {
						t.Fatalf("partial evidence changed: %s", data)
					}
					roles := [...]string{"control_before", "candidate", "control_after"}
					for i, sample := range progress.Samples {
						if sample.Run != i/3+1 || sample.Role != roles[i%3] {
							t.Fatalf("sample attribution changed: %s", data)
						}
					}
				})
			}
		}
	}
}
