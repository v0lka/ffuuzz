package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"

	"github.com/rs/zerolog"
)

type partialControlledReplay struct {
	calls  int
	cancel context.CancelFunc
}

func (r *partialControlledReplay) ReplayIsolatedSession(_ context.Context, session model.RecordingSession, _ string, _ time.Duration, _ []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	r.calls++
	if r.calls == 7 {
		r.cancel()
		return nil, context.Canceled
	}
	exchange := session.Entries[0]
	status := 200
	if exchange.Request.Query == "trigger" {
		status = 500
	}
	return []model.ExchangeResult{{Exchange: exchange, StatusCode: status, RequestSent: true, TimeoutMs: 100}}, nil
}

func TestReproductionFailurePreservesEffectiveRunBounds(t *testing.T) {
	for _, requested := range []int{1, 2} {
		t.Run(fmt.Sprintf("requested_%d", requested), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "same", Request: model.RequestData{Method: "GET", Path: "/"}}}}
			candidate := control
			candidate.Entries = append([]model.Exchange(nil), control.Entries...)
			candidate.Entries[0].Request.Query = "trigger"
			replay := &partialControlledReplay{cancel: cancel}
			_, evidence, err := triage.NewTriager().ConfirmServerError(ctx, triage.ServerErrorCheck{
				Candidate: candidate, Control: control, ExchangeIndex: 0, HTTPStatus: 500,
				BaseURL: "http://example.invalid", Runs: requested, Timeout: time.Second,
			}, replay, zerolog.Nop())
			if !errors.Is(err, context.Canceled) || evidence.Runs != 3 || evidence.CompletedRuns != 2 {
				t.Fatalf("expected partial controlled evidence: evidence=%+v err=%v", evidence, err)
			}
			initial := reproductionEvidence(evidence)
			job := &reproductionJob{attempt: model.ReproductionAttempt{Runs: requested, Result: initial}}
			job.failJob(ctx, "finding")

			expected := initial
			expected.Samples = append([]model.ReproductionSample(nil), initial.Samples...)
			expected.ErrorCode = "CANCELED"
			result := job.attempt.Result
			if job.attempt.Status != model.ReproduceFailed || !reflect.DeepEqual(result, expected) {
				t.Fatalf("failure changed controlled evidence: got=%+v want=%+v status=%s", result, expected, job.attempt.Status)
			}
			if result.CompletedRuns > result.Runs || result.HealthyControls > result.Runs*2 || len(result.Samples) > result.Runs*3 {
				t.Fatalf("partial evidence exceeds public run bounds: %+v", result)
			}
			for _, sample := range result.Samples {
				if sample.Run > result.Runs {
					t.Fatalf("sample run exceeds public run bound: %+v", result)
				}
			}
		})
	}
}

func TestReproductionFailureWithoutEvidenceUsesRequestedRuns(t *testing.T) {
	for _, requested := range []int{1, 2, 3, 20} {
		for _, canceled := range []bool{false, true} {
			t.Run(fmt.Sprintf("requested_%d/canceled_%t", requested, canceled), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if canceled {
					cancel()
				}
				initial := model.ReproductionResult{Verdict: "incomplete"}
				job := &reproductionJob{attempt: model.ReproductionAttempt{Runs: requested, Result: initial}}
				job.failJob(ctx, "finding")
				expected := initial
				expected.Runs = requested
				expected.ErrorCode = "REPLAY_FAILED"
				if canceled {
					expected.ErrorCode = "CANCELED"
				}
				if job.attempt.Status != model.ReproduceFailed || !reflect.DeepEqual(job.attempt.Result, expected) {
					t.Fatalf("failure without evidence: got=%+v want=%+v status=%s", job.attempt.Result, expected, job.attempt.Status)
				}
			})
		}
	}
}
