package triage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type headerObservationReplay struct {
	observe func(context.Context, model.Exchange) model.ExchangeResult
	live    int
	calls   int
}

func (r *headerObservationReplay) ReplayIsolatedSession(ctx context.Context, session model.RecordingSession, _ string, _ time.Duration, _ []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	ex := session.Entries[len(session.Entries)-1]
	result := r.observe(ctx, ex)
	result.Exchange, result.RequestSent, result.TimeoutMs = ex, true, 1000
	n := result.RetainedResponseBytes()
	r.live += n
	r.calls++
	result.ReleaseResponse = sync.OnceFunc(func() { r.live -= n })
	return []model.ExchangeResult{result}, nil
}

func headerComparisonCheck() FormalCheck {
	control := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "control"}}
	candidate := model.CloneExchange(control)
	candidate.Request.Query = "candidate"
	return FormalCheck{Candidate: model.RecordingSession{Entries: []model.Exchange{candidate}}, Control: model.RecordingSession{Entries: []model.Exchange{control}}, ExchangeIndex: 0, Type: model.FindingHeaderChange, RuleID: "header-test", Config: model.AnomalyConfig{DetectHeaderChanges: true}, BaseURL: "http://target.test", Runs: 20, Timeout: time.Second}
}

// Separate observations share the comparison ceiling even when their bodies are empty.
func TestFormalComparisonIncludesRetainedHeaders(t *testing.T) {
	value := strings.Repeat("x", 2<<20)
	rep := &headerObservationReplay{observe: func(context.Context, model.Exchange) model.ExchangeResult {
		return model.ExchangeResult{StatusCode: 200, RespHeaders: http.Header{"Content-Security-Policy": {value}}}
	}}
	ok, evidence, err := NewTriager().ConfirmFormal(context.Background(), headerComparisonCheck(), rep, zerolog.Nop())
	if err != nil || ok || evidence.Verdict != "comparison_limit" || evidence.CompletedRuns >= 20 || rep.calls > 16 || rep.live != 0 {
		t.Fatal("headers escaped the comparison ceiling", ok, evidence.Verdict, evidence.CompletedRuns, rep.calls, rep.live, err)
	}
}

// Healthy controls cannot turn a locally unavailable candidate into a negative verdict.
func TestControlledCaptureLimitIsInconclusive(t *testing.T) {
	for _, kind := range []model.FindingType{model.FindingHeaderChange, model.FindingTimeout, model.FindingServerError} {
		for _, localErr := range []error{model.ErrResponseMemory, model.ErrResponseHeadersTooLarge, model.ErrResponseCaptureIncomplete} {
			t.Run(string(kind)+"/"+localErr.Error(), func(t *testing.T) {
				check := headerComparisonCheck()
				rep := &headerObservationReplay{observe: func(_ context.Context, ex model.Exchange) model.ExchangeResult {
					r := model.ExchangeResult{StatusCode: 200}
					if ex.Request.Query == "candidate" {
						r.Err, r.FailurePhase = localErr, model.PhaseResponseHeaders
					}
					return r
				}}
				var ok bool
				var verdict string
				var err error
				switch kind {
				case model.FindingTimeout:
					var e *model.TimeoutEvidence
					ok, e, err = NewTriager().ConfirmTimeout(context.Background(), TimeoutCheck{Candidate: check.Candidate, Control: check.Control, Phase: model.PhaseResponseHeaders, Timeout: time.Second}, rep, zerolog.Nop())
					verdict = e.Verdict
				case model.FindingServerError:
					var e *model.ServerErrorEvidence
					ok, e, err = NewTriager().ConfirmServerError(context.Background(), ServerErrorCheck{Candidate: check.Candidate, Control: check.Control, HTTPStatus: 500, Timeout: time.Second}, rep, zerolog.Nop())
					verdict = e.Verdict
				default:
					var e *model.FormalEvidence
					ok, e, err = NewTriager().ConfirmFormal(context.Background(), check, rep, zerolog.Nop())
					verdict = e.Verdict
				}
				if err != nil || ok || verdict != responseCaptureVerdict(localErr) || rep.calls != 2 || rep.live != 0 {
					t.Fatal("capture failure became a target verdict or leaked", ok, verdict, rep.calls, rep.live, err)
				}
			})
		}
	}
}

func TestFormalBaselineRejectsCaptureLimitAndReleases(t *testing.T) {
	check := headerComparisonCheck()
	rep := &headerObservationReplay{observe: func(context.Context, model.Exchange) model.ExchangeResult {
		return model.ExchangeResult{StatusCode: 200, Err: model.ErrResponseMemory}
	}}
	baseline, err := NewTriager().CollectFormalBaseline(context.Background(), check.Control, 0, check.BaseURL, check.Timeout, nil, false, rep, zerolog.Nop())
	if baseline != nil || !errors.Is(err, model.ErrResponseMemory) || rep.calls != 1 || rep.live != 0 {
		t.Fatal("limited baseline was accepted or retained", baseline, rep.live, err)
	}
}

// Typed target resets remain valid criterion evidence, unlike local capture failures.
func TestFormalCaptureLimitsPreserveConnectionResetCriterion(t *testing.T) {
	check := headerComparisonCheck()
	check.Type, check.RuleID, check.Config = model.FindingConnectionError, "connection:reset:response_headers", model.AnomalyConfig{DetectConnectionResets: true}
	check.Runs = 3
	rep := &headerObservationReplay{observe: func(_ context.Context, ex model.Exchange) model.ExchangeResult {
		r := model.ExchangeResult{StatusCode: 200}
		if ex.Request.Query == "candidate" {
			r.StatusCode, r.Err, r.FailurePhase = 0, syscall.ECONNRESET, model.PhaseResponseHeaders
		}
		return r
	}}
	ok, evidence, err := NewTriager().ConfirmFormal(context.Background(), check, rep, zerolog.Nop())
	if err != nil || !ok || evidence.Verdict != "confirmed" || rep.live != 0 {
		t.Fatal("target reset was misclassified as local capture exhaustion", ok, evidence, rep.live, err)
	}
}

func TestFormalHeaderLeaseReleasedOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rep := &headerObservationReplay{observe: func(_ context.Context, ex model.Exchange) model.ExchangeResult {
		if ex.Request.Query == "candidate" {
			cancel()
		}
		return model.ExchangeResult{StatusCode: 200, RespHeaders: http.Header{"Content-Security-Policy": {strings.Repeat("x", 128<<10)}}}
	}}
	ok, evidence, err := NewTriager().ConfirmFormal(ctx, headerComparisonCheck(), rep, zerolog.Nop())
	if !errors.Is(err, context.Canceled) || ok || evidence.Verdict != "incomplete" || rep.live != 0 {
		t.Fatal("cancelled comparison retained header leases", evidence.Verdict, rep.live, err)
	}
}

// A limited setup response makes an unreached target inconclusive as well.
type headerPrefixReplay struct {
	limited     error
	calls, live int
	sessionErr  bool
}

func (r *headerPrefixReplay) ReplayIsolatedSession(_ context.Context, session model.RecordingSession, _ string, _ time.Duration, _ []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	r.calls++
	candidate := session.Entries[1].Request.Query == "candidate"
	var out []model.ExchangeResult
	for i, ex := range session.Entries {
		result := model.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 200, TimeoutMs: 1000, RespHeaders: http.Header{"X-Probe": {"owned"}}}
		if candidate && i == 0 {
			result.Err = r.limited
			result.FailurePhase = model.PhaseResponseHeaders
		}
		r.live++
		result.ReleaseResponse = sync.OnceFunc(func() { r.live-- })
		out = append(out, result)
		if result.Err != nil {
			if r.sessionErr {
				return out, r.limited
			}
			break
		}
	}
	return out, nil
}
func TestControlledPrefixCaptureLimitIsInconclusive(t *testing.T) {
	for _, kind := range []model.FindingType{model.FindingHeaderChange, model.FindingTimeout, model.FindingServerError} {
		for _, localErr := range []error{model.ErrResponseMemory, model.ErrResponseHeadersTooLarge, model.ErrResponseCaptureIncomplete} {
			for _, sessionErr := range []bool{false, true} {
				t.Run(string(kind)+"/"+localErr.Error()+fmt.Sprint(sessionErr), func(t *testing.T) {
					check := headerComparisonCheck()
					setup := model.Exchange{RequestID: "setup", Request: model.RequestData{Method: "POST", Path: "/setup"}}
					check.Candidate.Entries = append([]model.Exchange{setup}, check.Candidate.Entries...)
					check.Control.Entries = append([]model.Exchange{model.CloneExchange(setup)}, check.Control.Entries...)
					check.ExchangeIndex = 1
					rep := &headerPrefixReplay{limited: localErr, sessionErr: sessionErr}
					var ok bool
					var verdict string
					var err error
					switch kind {
					case model.FindingTimeout:
						var e *model.TimeoutEvidence
						ok, e, err = NewTriager().ConfirmTimeout(context.Background(), TimeoutCheck{Candidate: check.Candidate, Control: check.Control, ExchangeIndex: 1, Phase: model.PhaseResponseHeaders, Timeout: time.Second}, rep, zerolog.Nop())
						verdict = e.Verdict
					case model.FindingServerError:
						var e *model.ServerErrorEvidence
						ok, e, err = NewTriager().ConfirmServerError(context.Background(), ServerErrorCheck{Candidate: check.Candidate, Control: check.Control, ExchangeIndex: 1, HTTPStatus: 500, Timeout: time.Second}, rep, zerolog.Nop())
						verdict = e.Verdict
					default:
						var e *model.FormalEvidence
						ok, e, err = NewTriager().ConfirmFormal(context.Background(), check, rep, zerolog.Nop())
						verdict = e.Verdict
					}
					if err != nil || ok || verdict != responseCaptureVerdict(localErr) || rep.calls != 2 || rep.live != 0 {
						t.Fatal("limited preparation became a negative target verdict", ok, verdict, rep.calls, rep.live, err)
					}
				})
			}
		}
	}
}
