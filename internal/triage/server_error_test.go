package triage

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func serverErrorTestCheck() ServerErrorCheck {
	c := timeoutTestCheck()
	return ServerErrorCheck{Candidate: c.Candidate, Control: c.Control, ExchangeIndex: c.ExchangeIndex, HTTPStatus: 500, Runs: 3, Timeout: 100 * time.Millisecond, ExtractionRules: c.ExtractionRules}
}

func TestServerErrorConfirmationSpecificRule(t *testing.T) {
	for _, kind := range []string{"confirmed", "dynamic", "baseline5xx", "unstable", "other5xx", "timeout", "earlier5xx", "wrong budget", "unwritten", "half of four"} {
		t.Run(kind, func(t *testing.T) {
			check := serverErrorTestCheck()
			if kind == "half of four" {
				check.Runs = 4
			}
			calls := 0
			contexts := map[*replayer.WorkerContext]bool{}
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, wc *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				if len(s.Entries) != 2 || len(rules) != 1 || contexts[wc] || len(wc.Variables) > 0 {
					t.Fatal("lost prefix/rules/state isolation")
				}
				contexts[wc] = true
				wc.Variables["dirty"] = "yes"
				candidate := s.Entries[1].Request.Query == "trigger"
				r := replayer.ExchangeResult{Exchange: s.Entries[1], StatusCode: 200, RequestSent: true, TimeoutMs: 100, RespBody: []byte(fmt.Sprintf("dynamic-id=%d:%s", calls, string(make([]byte, 300))))}
				if candidate || kind == "baseline5xx" {
					r.StatusCode = 500
				}
				if !candidate && kind == "unstable" && calls == 9 {
					r.StatusCode = 503
				}
				if !candidate && kind == "dynamic" && calls%2 == 0 {
					r.StatusCode = 201
				}
				if candidate {
					switch kind {
					case "other5xx":
						r.StatusCode = 503
					case "timeout":
						r.Err = context.DeadlineExceeded
						r.FailurePhase = replayer.PhaseResponseHeaders
					case "wrong budget":
						r.TimeoutMs = 200
					case "unwritten":
						r.RequestSent = false
					case "half of four":
						if calls > 6 {
							r.StatusCode = 200
						}
					case "earlier5xx":
						return []replayer.ExchangeResult{{Exchange: s.Entries[0], StatusCode: 500, RequestSent: true, TimeoutMs: 100}, {Exchange: s.Entries[1], StatusCode: 200, RequestSent: true, TimeoutMs: 100}}, nil
					}
				}
				s.Entries[1].Request.Headers["X-Test"][0] = "changed"
				return []replayer.ExchangeResult{{Exchange: s.Entries[0], StatusCode: 200, RequestSent: true, TimeoutMs: 100}, r}, nil
			}}
			ok, evidence, err := NewTriager().ConfirmServerError(context.Background(), check, rep, zerolog.Nop())
			want := kind == "confirmed" || kind == "dynamic"
			if err != nil || ok != want || evidence.CompletedRuns != check.Runs || calls != 3*check.Runs {
				t.Fatalf("ok=%v evidence=%+v err=%v", ok, evidence, err)
			}
			if kind == "baseline5xx" && evidence.Verdict != "baseline_server_error" {
				t.Fatalf("baseline verdict=%s", evidence.Verdict)
			}
			if kind == "dynamic" && len(evidence.ControlStatuses) != 2 {
				t.Fatalf("dynamic controls=%v", evidence.ControlStatuses)
			}
			for _, sample := range evidence.Samples {
				body, _ := base64.StdEncoding.DecodeString(sample.ResponseSnippetB64)
				if len(body) > 256 {
					t.Fatal("unbounded sample")
				}
			}
			if check.Control.Entries[1].Request.Headers["X-Test"][0] != "original" {
				t.Fatal("replay modified corpus")
			}
		})
	}
}

func TestServerErrorConfirmationValidationAndCancellation(t *testing.T) {
	for _, kind := range []string{"invalid code", "same request", "wrong prefix", "wrong index", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			check := serverErrorTestCheck()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "invalid code":
				check.HTTPStatus = 600
			case "same request":
				check.Control = check.Candidate
			case "wrong prefix":
				check.Control.Entries[0].Request.Path = "/unrelated"
			case "wrong index":
				check.ExchangeIndex = -1
			case "cancelled":
				cancel()
			}
			rep := &mockReplayer{replayFn: func(context.Context, model.RecordingSession, string, *replayer.WorkerContext, []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				t.Fatal("invalid/cancelled check was replayed")
				return nil, nil
			}}
			ok, _, err := NewTriager().ConfirmServerError(ctx, check, rep, zerolog.Nop())
			if ok || err == nil {
				t.Fatal("invalid/cancelled check accepted")
			}
		})
	}
}

func TestServerErrorSignatureIncludesQueryHeadersAndCookiePolicy(t *testing.T) {
	hit := anomaly.AnomalyHit{Type: model.FindingServerError, Method: "GET", Endpoint: "/target", Exchange: model.Exchange{Request: model.RequestData{Method: "GET", Path: "/target", Query: "q=one", Headers: http.Header{"X-Probe": {"one"}}}}}
	hit.Details.HTTPStatus = 500
	base := NewTriager().Signature(hit)
	metadata := hit
	metadata.Exchange = model.CloneExchange(hit.Exchange)
	invalidHint := math.NaN()
	metadata.Exchange.Request.SchemaHints = []model.ParameterHint{{Minimum: &invalidHint}}
	metadata.Exchange.Request.BodyTruncated = true
	metadata.Exchange.ReplayState = &model.ReplayState{Step: "unused-draft-metadata"}
	if NewTriager().Signature(metadata) != base {
		t.Fatal("non-wire metadata changed request fingerprint")
	}
	for _, kind := range []string{"query", "header", "policy", "index"} {
		other := hit
		other.Exchange = model.CloneExchange(hit.Exchange)
		switch kind {
		case "query":
			other.Exchange.Request.Query = "q=two"
		case "header":
			other.Exchange.Request.Headers["X-Probe"][0] = "two"
		case "policy":
			other.Exchange.ReplayState = &model.ReplayState{SuppressCookies: true}
		case "index":
			other.HitExchangeIndex = 1
		}
		if NewTriager().Signature(other) == base {
			t.Fatalf("%s mutation deduplicated with another payload", kind)
		}
	}
}

func TestServerErrorConfirmationRunBoundsAndLastCancellation(t *testing.T) {
	for _, runs := range []int{1, 21} {
		check := serverErrorTestCheck()
		check.Runs = runs
		calls := 0
		rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
			calls++
			r := replayer.ExchangeResult{Exchange: s.Entries[1], StatusCode: 200, RequestSent: true, TimeoutMs: 100}
			if s.Entries[1].Request.Query == "trigger" {
				r.StatusCode = 500
			}
			return []replayer.ExchangeResult{{}, r}, nil
		}}
		ok, evidence, err := NewTriager().ConfirmServerError(context.Background(), check, rep, zerolog.Nop())
		want := 3
		if runs > 20 {
			want = 20
		}
		if err != nil || !ok || evidence.Runs != want || calls != want*3 {
			t.Fatalf("run bounds: %v %+v %v", ok, evidence, err)
		}
	}
	check := serverErrorTestCheck()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		calls++
		r := replayer.ExchangeResult{Exchange: s.Entries[1], StatusCode: 200, RequestSent: true, TimeoutMs: 100}
		if s.Entries[1].Request.Query == "trigger" {
			r.StatusCode = 500
		}
		if calls == 9 {
			cancel()
		}
		return []replayer.ExchangeResult{{}, r}, nil
	}}
	ok, evidence, err := NewTriager().ConfirmServerError(ctx, check, rep, zerolog.Nop())
	if ok || err == nil || evidence.Verdict != "incomplete" {
		t.Fatalf("last cancellation: %v %+v %v", ok, evidence, err)
	}
}
