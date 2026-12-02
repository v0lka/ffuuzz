package triage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

type FormalCheck struct {
	Sequence        *model.SequenceCriterion
	Candidate       model.RecordingSession
	Control         model.RecordingSession
	ExchangeIndex   int
	Type            model.FindingType
	RuleID          string
	Config          model.AnomalyConfig
	BaseURL         string
	Runs            int
	Timeout         time.Duration
	ExtractionRules []model.ResponseExtractionRule
}

func observeFormal(ctx context.Context, s model.RecordingSession, idx int, base string, budget time.Duration, rules []model.ResponseExtractionRule, stopRedirect bool, rep SessionReplayer, logger zerolog.Logger) (model.ExchangeResult, error) {
	if err := ctx.Err(); err != nil {
		return model.ExchangeResult{}, err
	}
	results, err := rep.ReplayIsolatedSession(ctx, replayPrefix(s, idx, stopRedirect), base, budget, rules)
	defer model.ReleaseExchangeResults(results)
	if ctx.Err() != nil {
		return model.ExchangeResult{}, ctx.Err()
	}
	if err != nil {
		return model.ExchangeResult{}, err
	}
	if err := responseCaptureError(results); err != nil {
		return model.ExchangeResult{}, err
	}
	if len(results) <= idx || results[idx].Exchange.RequestID != s.Entries[idx].RequestID {
		return model.ExchangeResult{}, nil
	}
	result := results[idx]
	results[idx].ReleaseResponse = nil // transfer only the selected response lease
	if result.TimeoutMs != budget.Milliseconds() {
		result.RequestSent = false
	}
	return result, nil
}

// CollectFormalBaseline never substitutes recorded bodies or latency for live
// observations. Cookie jars and extracted variables are isolated per replay.
func (t *Triager) CollectFormalBaseline(ctx context.Context, control model.RecordingSession, idx int, base string, budget time.Duration, rules []model.ResponseExtractionRule, stopRedirect bool, rep SessionReplayer, logger zerolog.Logger) (*anomaly.BaselineEntry, error) {
	if idx < 0 || idx >= len(control.Entries) || budget < time.Millisecond {
		return nil, fmt.Errorf("invalid live baseline target or budget")
	}
	var controls []model.ExchangeResult
	defer func() { model.ReleaseExchangeResults(controls) }()
	for i := 0; i < 3; i++ {
		r, err := observeFormal(ctx, control, idx, base, budget, rules, stopRedirect, rep, logger)
		if err != nil {
			return nil, err
		}
		controls = append(controls, r)
		observeRestoredControl(ctx, rep, control, idx, base, budget, rules, stopRedirect, r)
	}
	baseline := anomaly.LiveBaseline(controls, control.Entries[idx].Request, base)
	if baseline != nil {
		controls = nil
	} // transfer leases with the live baseline
	return baseline, nil
}

// ConfirmFormal compares the exact saved rule against all fresh before/after
// controls, then requires a strict majority on the same target exchange.
func (t *Triager) ConfirmFormal(ctx context.Context, c FormalCheck, rep SessionReplayer, logger zerolog.Logger) (bool, *model.FormalEvidence, error) {
	runs := min(max(c.Runs, 3), 20)
	e := &model.FormalEvidence{Verdict: "invalid_input", RuleID: c.RuleID, Runs: runs}
	idx := c.ExchangeIndex
	controlIdx := idx
	if c.Sequence != nil {
		var err error
		controlIdx, err = stateful.ValidateSequencePair(c.Control.Entries, c.Candidate.Entries, idx, c.Sequence)
		if err != nil {
			return false, e, err
		}
	}
	if idx < 0 || idx >= len(c.Candidate.Entries) || controlIdx < 0 || controlIdx >= len(c.Control.Entries) || c.Timeout < time.Millisecond || c.RuleID == "" || !anomaly.IsFormalType(c.Type) {
		return false, e, fmt.Errorf("missing formal criterion, target or budget")
	}
	if c.Sequence == nil {
		for i := 0; i < idx; i++ {
			a, b := c.Candidate.Entries[i], c.Control.Entries[i]
			if a.RequestID != b.RequestID || !reflect.DeepEqual(a.Request, b.Request) || !reflect.DeepEqual(a.ReplayState, b.ReplayState) {
				return false, e, fmt.Errorf("formal control has a different preparation prefix")
			}
		}
		a, b := c.Candidate.Entries[idx], c.Control.Entries[idx]
		if a.RequestID != b.RequestID || reflect.DeepEqual(serverErrorInputFrom(a), serverErrorInputFrom(b)) {
			return false, e, fmt.Errorf("formal control must restore the same exchange with a different wire input")
		}
	}
	var controls, candidates []model.ExchangeResult
	defer func() { model.ReleaseExchangeResults(controls); model.ReleaseExchangeResults(candidates) }()
	retainedResponseBytes := 0
	for run := 1; run <= runs; run++ {
		for _, role := range []string{"control_before", "candidate", "control_after"} {
			session := c.Control
			target := controlIdx
			if role == "candidate" {
				session = c.Candidate
				target = idx
			}
			r, err := observeFormal(ctx, session, target, c.BaseURL, c.Timeout, c.ExtractionRules, c.Config.DetectRedirects, rep, logger)
			if err != nil {
				if verdict := responseCaptureVerdict(err); verdict != "" {
					e.Verdict = verdict
					return false, e, nil
				}
				e.Verdict = "incomplete"
				return false, e, err
			}
			if c.Sequence != nil && !sameSequenceOccurrence(r.Exchange, session.Entries[target], true) {
				r.RequestSent = false
			}
			if role != "candidate" {
				observeRestoredControl(ctx, rep, session, target, c.BaseURL, c.Timeout, c.ExtractionRules, c.Config.DetectRedirects, r)
			}
			outcome := "transport_error"
			if !r.RequestSent {
				outcome = "unreached"
			} else if anomaly.CompleteResponse(r) {
				outcome = "response"
			}
			hash := sha256.Sum256(r.RespBody)
			e.Samples = append(e.Samples, model.FormalSample{Run: run, Role: role, Outcome: outcome, HTTPStatus: r.StatusCode, ObservedMs: r.DurationMs, BodySize: len(r.RespBody), BodySHA256: hex.EncodeToString(hash[:]), Response: captureResponse(r)})
			// The comparison owns complete headers and body capacity, not just body length.
			retainedResponseBytes += r.RetainedResponseBytes()
			if retainedResponseBytes > 32<<20 {
				r.Release()
				e.Verdict = "comparison_limit"
				return false, e, nil
			}
			if role == "candidate" {
				candidates = append(candidates, r)
			} else {
				controls = append(controls, r)
				e.ControlSamples = len(controls)
			}
		}
		e.CompletedRuns++
	}
	e.ControlSamples = len(controls)
	if err := ctx.Err(); err != nil {
		e.Verdict = "incomplete"
		return false, e, err
	}
	baseline := anomaly.LiveBaseline(controls, c.Control.Entries[controlIdx].Request, c.BaseURL)
	if baseline == nil {
		e.Verdict = "unstable_control"
		return false, e, nil
	}
	detector := anomaly.NewMultiDetector(c.Config, logger)
	for i, r := range candidates {
		for _, hit := range detector.Detect(r.Exchange, r, baseline, c.Config) {
			if hit.Type == c.Type && hit.Details.RuleID == c.RuleID {
				e.MatchedRuns++
				e.Samples[i*3+1].Matched = true
				break
			}
		}
	}
	if e.MatchedRuns <= runs/2 {
		e.Verdict = "not_reproduced"
		return false, e, nil
	}
	if err := ctx.Err(); err != nil {
		e.Verdict = "incomplete"
		return false, e, err
	}
	e.Verdict = "confirmed"
	return true, e, nil
}

// Request IDs can repeat; a sequence proof also checks the stable recorded occurrence.
func sameSequenceOccurrence(actual, expected model.Exchange, sequence bool) bool {
	if actual.RequestID != expected.RequestID {
		return false
	}
	return !sequence || actual.ReplayState != nil && expected.ReplayState != nil && actual.ReplayState.Step == expected.ReplayState.Step
}
