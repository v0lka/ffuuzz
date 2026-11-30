package triage

import (
	"context"
	"fmt"
	"net/http"
	"syscall"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func formalTestCase(typ model.FindingType) (FormalCheck, func(model.Exchange, bool) replayer.ExchangeResult) {
	seed := serverErrorTestCheck()
	c := FormalCheck{Candidate: seed.Candidate, Control: seed.Control, ExchangeIndex: 1, Type: typ, BaseURL: "https://target.test", Runs: 3, Timeout: time.Second, ExtractionRules: seed.ExtractionRules}
	c.Candidate.Entries[1].Request.Query = "q=ffuuzz_marker_123&next=https%3A%2F%2Fevil.test%2Fpath"
	c.Control.Entries[1].Request.Query = "q=original"
	c.Config = model.AnomalyConfig{Detect5xx: true}
	switch typ {
	case model.FindingLatencyRegression:
		c.Config.LatencyMultiplier = 3
	case model.FindingRegexMatch:
		c.Config.RegexPatterns = []string{"fatal", "panic"}
	case model.FindingStatusCodeChange:
		c.Config.DetectStatusCodeChanges = true
	case model.FindingResponseSize:
		c.Config.DetectResponseSize = true
	case model.FindingHeaderChange:
		c.Config.DetectHeaderChanges = true
	case model.FindingResponseDiff:
		c.Config.DetectDiff = true
	case model.FindingConnectionError:
		c.Config.DetectConnectionResets = true
	case model.FindingOpenRedirect:
		c.Config.DetectRedirects = true
	case model.FindingReflection:
		c.Config.DetectReflections = true
	}
	result := func(ex model.Exchange, candidate bool) replayer.ExchangeResult {
		r := replayer.ExchangeResult{Exchange: ex, StatusCode: 200, RequestSent: true, DurationMs: 10, TimeoutMs: 1000, RespBody: []byte(`{"value":1}`), RespHeaders: http.Header{"Content-Security-Policy": {"default-src 'self'"}}}
		if candidate {
			switch typ {
			case model.FindingLatencyRegression:
				r.DurationMs = 300
			case model.FindingRegexMatch:
				r.RespBody = []byte("fatal error")
			case model.FindingStatusCodeChange:
				r.StatusCode = 403
			case model.FindingResponseSize:
				r.RespBody = make([]byte, 500)
			case model.FindingHeaderChange:
				r.RespHeaders = nil
			case model.FindingResponseDiff:
				r.RespBody = []byte(`{"value":1,"debug":true}`)
			case model.FindingConnectionError:
				r.Err = fmt.Errorf("read: %w", syscall.ECONNRESET)
				r.FailurePhase = replayer.PhaseResponseHeaders
				r.StatusCode = 0
			case model.FindingOpenRedirect:
				r.StatusCode = 302
				r.RespHeaders = http.Header{"Location": {"https://evil.test/path"}}
			case model.FindingReflection:
				r.RespBody = []byte("ffuuzz_marker_123")
			}
		}
		return r
	}
	controls := []replayer.ExchangeResult{result(c.Control.Entries[1], false), result(c.Control.Entries[1], false), result(c.Control.Entries[1], false)}
	b := anomaly.LiveBaseline(controls, c.Control.Entries[1].Request, c.BaseURL)
	r := result(c.Candidate.Entries[1], true)
	for _, hit := range anomaly.NewMultiDetector(c.Config, zerolog.Nop()).Detect(r.Exchange, r, b, c.Config) {
		if hit.Type == typ {
			c.RuleID = hit.Details.RuleID
			break
		}
	}
	return c, result
}

func TestEveryFormalRuleControlledConfirmation(t *testing.T) {
	types := []model.FindingType{model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection}
	for _, typ := range types {
		for _, scenario := range []string{"confirmed", "other anomaly", "unstable control", "half of four", "wrong budget", "earlier exchange"} {
			t.Run(string(typ)+"/"+scenario, func(t *testing.T) {
				c, result := formalTestCase(typ)
				if c.RuleID == "" {
					t.Fatal("detector didn't identify fixture")
				}
				if scenario == "half of four" {
					c.Runs = 4
				}
				calls := 0
				contexts := map[*replayer.WorkerContext]bool{}
				rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, wc *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
					calls++
					if len(s.Entries) != 2 || contexts[wc] || len(rules) != 1 || len(wc.Variables) > 0 {
						t.Fatal("lost prefix/rules/isolation")
					}
					contexts[wc] = true
					wc.Variables["dirty"] = "yes"
					candidate := s.Entries[1].Request.Query == c.Candidate.Entries[1].Request.Query
					if c.Config.DetectRedirects && (s.Entries[1].ReplayState == nil || !s.Entries[1].ReplayState.StopRedirect) {
						t.Fatal("redirect was followed")
					}
					r := result(s.Entries[1], candidate)
					if !candidate && scenario == "unstable control" && calls == 9 {
						r.StatusCode = 503
					}
					if candidate {
						switch scenario {
						case "other anomaly":
							r = result(s.Entries[1], false)
							r.StatusCode = 500
						case "half of four":
							if calls > 6 {
								r = result(s.Entries[1], false)
							}
						case "wrong budget":
							r.TimeoutMs = 999
						case "earlier exchange":
							return []replayer.ExchangeResult{result(s.Entries[0], true)}, nil
						}
					}
					return []replayer.ExchangeResult{result(s.Entries[0], false), r}, nil
				}}
				ok, e, err := NewTriager().ConfirmFormal(context.Background(), c, rep, zerolog.Nop())
				if err != nil || ok != (scenario == "confirmed") || calls != c.Runs*3 || e.ControlSamples != c.Runs*2 || len(e.Samples) != c.Runs*3 {
					t.Fatalf("ok=%v evidence=%+v err=%v", ok, e, err)
				}
				if scenario == "confirmed" && e.MatchedRuns != 3 {
					t.Fatal("wrong reproducibility")
				}
			})
		}
	}
}

func TestFormalValidationBoundsCancellationAndSpecificRegex(t *testing.T) {
	for _, scenario := range []string{"same request", "wrong prefix", "wrong index", "missing rule", "cancelled", "other pattern", "last cancellation", "bounds lower", "bounds upper"} {
		t.Run(scenario, func(t *testing.T) {
			c, result := formalTestCase(model.FindingRegexMatch)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch scenario {
			case "same request":
				c.Control = c.Candidate
			case "wrong prefix":
				c.Control.Entries[0].Request.Path = "/wrong"
			case "wrong index":
				c.ExchangeIndex = -1
			case "missing rule":
				c.RuleID = ""
			case "cancelled":
				cancel()
			case "bounds lower":
				c.Runs = 1
			case "bounds upper":
				c.Runs = 21
			}
			calls := 0
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				candidate := s.Entries[1].Request.Query == c.Candidate.Entries[1].Request.Query
				r := result(s.Entries[1], candidate)
				if candidate && scenario == "other pattern" {
					r.RespBody = []byte("panic")
				}
				if scenario == "last cancellation" && calls == 9 {
					cancel()
				}
				return []replayer.ExchangeResult{{}, r}, nil
			}}
			ok, e, err := NewTriager().ConfirmFormal(ctx, c, rep, zerolog.Nop())
			if scenario == "other pattern" {
				if err != nil || ok {
					t.Fatal("different regex confirmed original rule")
				}
				return
			}
			if scenario == "bounds lower" || scenario == "bounds upper" {
				want := 3
				if scenario == "bounds upper" {
					want = 20
				}
				if err != nil || !ok || e.Runs != want || calls != want*3 {
					t.Fatal("run bounds")
				}
				return
			}
			if ok || err == nil {
				t.Fatal("invalid/cancelled input accepted")
			}
		})
	}
}

func TestFormalFingerprintAndReflectionClassification(t *testing.T) {
	c, result := formalTestCase(model.FindingRegexMatch)
	r := result(c.Candidate.Entries[1], true)
	hit := anomaly.AnomalyHit{Type: c.Type, Exchange: r.Exchange, Details: model.FindingDetails{RuleID: c.RuleID}, HitExchangeIndex: 1}
	base := NewTriager().Signature(hit)
	hit.Details.RuleID = "another-pattern"
	if NewTriager().Signature(hit) == base {
		t.Fatal("different rules deduplicated")
	}
	if NewTriager().ScoreSeverity(model.FindingReflection, "/auth/", "GET", "sqli", 1, 200) != model.SeverityInfo || NewTriager().CategorizeFinding(model.FindingReflection, "sqli", nil, 200) != model.OWASPCatUncategorized {
		t.Fatal("reflection was treated as an injection exploit")
	}
}

func TestFormalMemoryBudgetRejectsIncompleteComparison(t *testing.T) {
	c, result := formalTestCase(model.FindingResponseSize)
	body := make([]byte, 8<<20)
	rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		r := result(s.Entries[1], false)
		r.RespBody = body
		return []replayer.ExchangeResult{{}, r}, nil
	}}
	ok, e, err := NewTriager().ConfirmFormal(context.Background(), c, rep, zerolog.Nop())
	if err != nil || ok || e.Verdict != "comparison_limit" || e.CompletedRuns >= 3 {
		t.Fatalf("ok=%v evidence=%+v err=%v", ok, e, err)
	}
}
