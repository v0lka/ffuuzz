package triage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"reflect"
	"sort"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

// ServerErrorCheck preserves the original response code and target exchange.
// Control restores that request while retaining the same preparation prefix.
type ServerErrorCheck struct {
	Sequence        *model.SequenceCriterion
	Candidate       model.RecordingSession
	Control         model.RecordingSession
	ExchangeIndex   int
	HTTPStatus      int
	BaseURL         string
	Runs            int
	Timeout         time.Duration
	ExtractionRules []model.ResponseExtractionRule
}

type serverErrorInput struct {
	Request         model.RequestData
	SuppressCookies bool
}

func serverErrorInputFrom(ex model.Exchange) serverErrorInput {
	request := ex.Request
	request.SchemaHints = nil
	request.BodyTruncated = false
	return serverErrorInput{Request: request, SuppressCookies: ex.ReplayState != nil && ex.ReplayState.SuppressCookies}
}

// ConfirmServerError measures fresh controls on the current target. Recorded
// baseline errors and dynamic response text cannot decide this comparison.
func (t *Triager) ConfirmServerError(ctx context.Context, check ServerErrorCheck, rep SessionReplayer, logger zerolog.Logger) (bool, *model.ServerErrorEvidence, error) {
	runs := min(max(check.Runs, 3), 20)
	evidence := &model.ServerErrorEvidence{Runs: runs, HTTPStatus: check.HTTPStatus, Verdict: "invalid_input"}
	idx := check.ExchangeIndex
	controlIdx := idx
	if check.Sequence != nil {
		var err error
		controlIdx, err = stateful.ValidateSequencePair(check.Control.Entries, check.Candidate.Entries, idx, check.Sequence)
		if err != nil {
			return false, evidence, err
		}
	}
	if idx < 0 || idx >= len(check.Candidate.Entries) || controlIdx < 0 || controlIdx >= len(check.Control.Entries) || check.Timeout < time.Millisecond || check.HTTPStatus < 500 || check.HTTPStatus > 599 {
		return false, evidence, fmt.Errorf("invalid server-error target, status or budget")
	}
	if check.Sequence == nil {
		for i := 0; i < idx; i++ {
			a, b := check.Candidate.Entries[i], check.Control.Entries[i]
			if a.RequestID != b.RequestID || !reflect.DeepEqual(a.Request, b.Request) || !reflect.DeepEqual(a.ReplayState, b.ReplayState) {
				return false, evidence, fmt.Errorf("server-error control has a different preparation prefix")
			}
		}
		a, b := check.Candidate.Entries[idx], check.Control.Entries[idx]
		if a.RequestID != b.RequestID || reflect.DeepEqual(serverErrorInputFrom(a), serverErrorInputFrom(b)) {
			return false, evidence, fmt.Errorf("server-error control must restore the same exchange with a different request or cookie policy")
		}
	}
	controlStatuses := map[int]bool{}
	allControls5xx := true
	captureUnavailable := false
	defer func() {
		for code := range controlStatuses {
			evidence.ControlStatuses = append(evidence.ControlStatuses, code)
		}
		sort.Ints(evidence.ControlStatuses)
	}()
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
		sample := model.ServerErrorSample{Run: run, Role: role, Outcome: "unreached"}
		if len(results) > target && sameSequenceOccurrence(results[target].Exchange, s.Entries[target], check.Sequence != nil) {
			r := results[target]
			if role != "candidate" && err == nil {
				observeRestoredControl(ctx, rep, s, target, check.BaseURL, check.Timeout, check.ExtractionRules, false, r)
			}
			sample.HTTPStatus, sample.ObservedMs, sample.TimeoutMs = r.StatusCode, r.DurationMs, r.TimeoutMs
			sample.BodySize = len(r.RespBody)
			sample.Response = captureResponse(r)
			hash := sha256.Sum256(r.RespBody)
			sample.BodySHA256 = hex.EncodeToString(hash[:])
			prefix := r.RespBody
			if len(prefix) > 256 {
				prefix = prefix[:256]
			}
			sample.ResponseSnippetB64 = base64.StdEncoding.EncodeToString(prefix)
			sample.Outcome = "transport_error"
			if r.Err == nil && r.ContextErr == nil && r.RequestSent && !r.BodyTruncated && r.StatusCode >= 100 && r.StatusCode <= 599 {
				sample.Outcome = "response"
				if r.StatusCode >= 500 {
					sample.Outcome = "server_error"
				}
			}
		}
		if ctx.Err() != nil {
			sample.Outcome = "cancelled"
			err = ctx.Err()
		}
		evidence.Samples = append(evidence.Samples, sample)
		if role != "candidate" {
			if sample.Outcome == "response" || sample.Outcome == "server_error" {
				controlStatuses[sample.HTTPStatus] = true
			}
			if sample.Outcome != "server_error" {
				allControls5xx = false
			}
		}
		if err != nil {
			return false, err
		}
		if sample.TimeoutMs != check.Timeout.Milliseconds() {
			return false, nil
		}
		if role != "candidate" {
			return sample.Outcome == "response", nil
		}
		return sample.Outcome == "server_error" && sample.HTTPStatus == check.HTTPStatus, nil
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
		if allControls5xx {
			evidence.Verdict = "baseline_server_error"
		}
		return false, evidence, nil
	}
	if evidence.MatchedRuns <= runs/2 {
		evidence.Verdict = "not_reproduced"
		return false, evidence, nil
	}
	evidence.Verdict = "confirmed"
	return true, evidence, nil
}
