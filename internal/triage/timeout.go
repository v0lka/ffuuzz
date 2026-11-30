package triage

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

// TimeoutCheck identifies the original rule and its per-request control.
// Both sessions must preserve the same preparation prefix; only the triggering
// exchange is restored in Control. Replays stop at ExchangeIndex.
type TimeoutCheck struct {
	Sequence        *model.SequenceCriterion
	Candidate       model.RecordingSession
	Control         model.RecordingSession
	ExchangeIndex   int
	Phase           string
	BaseURL         string
	Runs            int
	Timeout         time.Duration
	ExtractionRules []model.ResponseExtractionRule
}

// ConfirmTimeout compares control/candidate/control in fresh worker contexts.
// Every control must respond, and a strict majority of candidates must repeat
// the original timeout phase and budget. Another anomaly cannot confirm it.
func (t *Triager) ConfirmTimeout(ctx context.Context, check TimeoutCheck, rep SessionReplayer, logger zerolog.Logger) (bool, *model.TimeoutEvidence, error) {
	runs := min(max(check.Runs, 3), 20)
	evidence := &model.TimeoutEvidence{Runs: runs, Verdict: "invalid_input"}
	idx := check.ExchangeIndex
	controlIdx := idx
	if check.Sequence != nil {
		var err error
		controlIdx, err = stateful.ValidateSequencePair(check.Control.Entries, check.Candidate.Entries, idx, check.Sequence)
		if err != nil {
			return false, evidence, err
		}
	}
	if idx < 0 || idx >= len(check.Candidate.Entries) || controlIdx < 0 || controlIdx >= len(check.Control.Entries) || check.Timeout < time.Millisecond ||
		(check.Phase != model.PhaseResponseHeaders && check.Phase != model.PhaseResponseBody) {
		return false, evidence, fmt.Errorf("invalid timeout confirmation target, phase or budget")
	}
	if check.Sequence == nil {
		for i := 0; i < idx; i++ {
			a, b := check.Candidate.Entries[i], check.Control.Entries[i]
			if a.RequestID != b.RequestID || !reflect.DeepEqual(a.Request, b.Request) || !reflect.DeepEqual(a.ReplayState, b.ReplayState) {
				return false, evidence, fmt.Errorf("timeout control has a different preparation prefix")
			}
		}
		a, b := check.Candidate.Entries[idx], check.Control.Entries[idx]
		if a.RequestID != b.RequestID || (reflect.DeepEqual(a.Request, b.Request) && reflect.DeepEqual(a.ReplayState, b.ReplayState)) {
			return false, evidence, fmt.Errorf("timeout control must restore the same exchange with a different request or cookie policy")
		}
	}
	// Work on private snapshots: substitutions and mock replayers must not
	// modify the saved finding, control or another attempt's cookies/variables.
	detector := &anomaly.TimeoutDetector{}
	captureUnavailable := false
	observe := func(run int, role string) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		s, target := check.Control, controlIdx
		if role == "candidate" {
			s, target = check.Candidate, idx
		}
		results, err := rep.ReplayIsolatedSession(ctx, replayPrefix(s, target, false), check.BaseURL, check.Timeout, check.ExtractionRules)
		defer model.ReleaseExchangeResults(results)
		if err == nil {
			err = responseCaptureError(results)
		}
		captureUnavailable = responseCaptureVerdict(err) != ""
		sample := model.TimeoutSample{Run: run, Role: role, Outcome: "unreached"}
		if len(results) > target && sameSequenceOccurrence(results[target].Exchange, s.Entries[target], check.Sequence != nil) {
			r := results[target]
			if role != "candidate" && err == nil {
				observeRestoredControl(ctx, rep, s, target, check.BaseURL, check.Timeout, check.ExtractionRules, false, r)
			}
			sample.ObservedMs, sample.TimeoutMs, sample.HTTPStatus, sample.Phase = r.DurationMs, r.TimeoutMs, r.StatusCode, r.FailurePhase
			sample.Response = captureResponse(r)
			sample.Outcome = "transport_error"
			if anomaly.CompleteResponse(r) {
				sample.Outcome = "response"
			} else if len(detector.Detect(r.Exchange, r, nil, model.AnomalyConfig{})) > 0 {
				sample.Outcome = "timeout"
			}
		}
		if ctx.Err() != nil {
			sample.Outcome = "cancelled"
			err = ctx.Err()
		}
		evidence.Samples = append(evidence.Samples, sample)
		if err != nil {
			return false, err
		}
		budgetMatches := sample.TimeoutMs == check.Timeout.Milliseconds()
		if role != "candidate" {
			return budgetMatches && sample.Outcome == "response", nil
		}
		return budgetMatches && sample.Outcome == "timeout" && sample.Phase == check.Phase, nil
	}
	var err error
	evidence.CompletedRuns, evidence.HealthyControlPairs, evidence.MatchedRuns, err = compareControlled(runs, observe)
	if err != nil {
		if captureUnavailable && ctx.Err() == nil {
			evidence.Verdict = responseCaptureVerdict(err)
			return false, evidence, nil
		}
		evidence.Verdict = "incomplete"
		return false, evidence, err
	}
	if evidence.HealthyControlPairs != runs {
		evidence.Verdict = "unstable_control"
		return false, evidence, nil
	}
	if evidence.MatchedRuns <= runs/2 {
		evidence.Verdict = "not_reproduced"
		return false, evidence, nil
	}
	evidence.Verdict = "confirmed"
	return true, evidence, nil
}
