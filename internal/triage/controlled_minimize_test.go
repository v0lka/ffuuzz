package triage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestControlledMinimizationKeepsEveryFormalRule(t *testing.T) {
	for _, typ := range []model.FindingType{model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection} {
		t.Run(string(typ), func(t *testing.T) {
			check, observe := formalTestCase(typ)
			noise := model.Exchange{RequestID: "noise", Request: model.RequestData{Method: "GET", Path: "/noise"}}
			check.Candidate.Entries = append(check.Candidate.Entries[:1], append([]model.Exchange{noise}, check.Candidate.Entries[1:]...)...)
			check.Control.Entries = append(check.Control.Entries[:1], append([]model.Exchange{noise}, check.Control.Entries[1:]...)...)
			check.ExchangeIndex = 2
			before, _ := json.Marshal(check)
			contexts := map[*replayer.WorkerContext]bool{}
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, wc *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				if contexts[wc] || len(wc.Variables) != 0 || len(rules) != len(check.ExtractionRules) {
					t.Fatal("replay state or extraction lost")
				}
				contexts[wc] = true
				var out []replayer.ExchangeResult
				for _, ex := range s.Entries {
					out = append(out, observe(ex, ex.RequestID == "target" && ex.Request.Query != "q=original"))
				}
				return out, nil
			}}
			result, err := NewTriager().MinimizeControlled(context.Background(), ControlledCheck{FormalCheck: check}, MinimizeOptions{MaxChecks: 8}, rep, zerolog.Nop())
			if err != nil || !result.Info.Changed || result.Info.FormalEvidence == nil || result.Info.FormalEvidence.RuleID != check.RuleID || result.Info.FormalEvidence.Verdict != "confirmed" || result.Check.ExchangeIndex != 1 || !reflect.DeepEqual(result.Info.KeptOriginalIndices, []int{0, 2}) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			after, _ := json.Marshal(check)
			if string(before) != string(after) {
				t.Fatal("input was mutated")
			}
		})
	}
}

func TestControlledMinimizationRejectsDifferentFailureAndFinalDrift(t *testing.T) {
	for _, scenario := range []string{"same", "other_status", "unstable_control", "final_drift", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			seed := serverErrorTestCheck()
			c := ControlledCheck{FormalCheck: FormalCheck{Candidate: seed.Candidate, Control: seed.Control, ExchangeIndex: 1, Type: model.FindingServerError, Timeout: time.Second, Runs: 3}, HTTPStatus: 500}
			c.Candidate.Entries = c.Candidate.Entries[:2]
			c.Control.Entries = c.Control.Entries[:2]
			c.Candidate.Entries[1].Request.Query = ""
			c.Control.Entries[1].Request.Query = ""
			c.Candidate.Entries[1].Request.Headers = http.Header{"Content-Type": {"application/json"}}
			c.Control.Entries[1].Request.Headers = http.Header{"Content-Type": {"application/json"}}
			c.Candidate.Entries[1].Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"trigger":true,"noise":"xxxxxxxxxxxxxxxx","large":9007199254740993}`))
			c.Control.Entries[1].Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"trigger":false}`))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				var out []replayer.ExchangeResult
				for _, ex := range s.Entries {
					r := replayer.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 200, TimeoutMs: 1000}
					if ex.RequestID == "target" {
						raw, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
						candidate := strings.Contains(string(raw), `"trigger":true`)
						if candidate {
							r.StatusCode = 500
						}
						if candidate && !strings.Contains(string(raw), `"noise"`) && scenario == "other_status" {
							r.StatusCode = 503
						}
						if !candidate && calls > 9 && scenario == "unstable_control" {
							r.StatusCode = 500
						}
						if calls > 18 && scenario == "final_drift" {
							r.StatusCode = 200
						}
						if calls == 11 && scenario == "cancel" {
							cancel()
						}
					}
					out = append(out, r)
				}
				return out, nil
			}}
			result, err := NewTriager().MinimizeControlled(ctx, c, MinimizeOptions{MaxChecks: 3}, rep, zerolog.Nop())
			if result == nil {
				t.Fatal(err)
			}
			if scenario == "same" {
				if !result.Info.Changed || result.Info.ServerErrorEvidence.Verdict != "confirmed" {
					t.Fatalf("no reduction: %+v %v", result.Info, err)
				}
			} else if result.Info.Changed {
				t.Fatalf("accepted %s", scenario)
			}
			if calls > 27 || result.Info.Checks > 3 {
				t.Fatal("comparison budget exceeded")
			}
			if scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation=%v", err)
			}
		})
	}
}

func TestReductionPreservesRawStructure(t *testing.T) {
	for _, tc := range []struct{ ct, raw, keep string }{
		{"application/json", `{"noise":[1,2],"trigger":9007199254740993,"escaped":"a\\b"}`, `9007199254740993`},
		{"application/x-www-form-urlencoded", `trigger=%252f&trigger=%2f&noise=a+b`, `trigger=%252f&trigger=%2f`},
		{"application/xml", `<?xml version="1.0"?><a:r xmlns:a="urn:x"><a:keep id="1">&amp;</a:keep><a:noise>n</a:noise></a:r>`, `<a:keep id="1">&amp;</a:keep>`},
		{"multipart/form-data; boundary=bound", "--bound\r\nContent-Disposition: form-data; name=\"keep\"; filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n\x00\xff\r\n--bound\r\nContent-Disposition: form-data; name=\"noise\"\r\n\r\nn\r\n--bound--\r\n", "filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n\x00\xff"},
	} {
		t.Run(tc.ct, func(t *testing.T) {
			found := false
			for _, cut := range bodyCuts([]byte(tc.raw), model.RequestData{Headers: http.Header{"Content-Type": {tc.ct}}}) {
				raw := tc.raw[:cut.start] + tc.raw[cut.end:]
				if strings.Contains(raw, tc.keep) && !strings.Contains(raw, "noise") {
					found = true
					if strings.Contains(tc.ct, "json") && !json.Valid([]byte(raw)) {
						t.Fatal("invalid JSON")
					}
				}
			}
			if !found {
				t.Fatal("no preserving reduction")
			}
		})
	}
	if jsonCuts([]byte(`{"a":1,"a":2}`)) != nil {
		t.Fatal("ambiguous JSON reduced")
	}
}

func TestTimeoutSignatureIncludesInputPreparationAndCriterion(t *testing.T) {
	base := anomaly.AnomalyHit{Type: model.FindingTimeout, Method: "GET", Endpoint: "/target", Exchange: model.Exchange{Request: model.RequestData{Method: "GET", Path: "/target", Query: "q=first"}}, HitExchangeIndex: 1, ControlSession: &model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/login"}}}}, Details: model.FindingDetails{TimeoutMs: 100, TimeoutPhase: replayer.PhaseResponseHeaders}}
	sig := NewTriager().Signature(base)
	for _, mutate := range []func(*anomaly.AnomalyHit){func(h *anomaly.AnomalyHit) { h.Exchange.Request.Query = "q=second" }, func(h *anomaly.AnomalyHit) { h.Details.TimeoutMs = 200 }, func(h *anomaly.AnomalyHit) { h.Details.TimeoutPhase = replayer.PhaseResponseBody }, func(h *anomaly.AnomalyHit) {
		h.ControlSession = &model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/other-login"}}}}
	}} {
		h := base
		mutate(&h)
		if NewTriager().Signature(h) == sig {
			t.Fatal("distinct timeout collapsed")
		}
	}
}

func TestControlledMinimizationTimeoutCriterionAndDeadline(t *testing.T) {
	for _, phase := range []string{replayer.PhaseResponseHeaders, replayer.PhaseResponseBody} {
		for _, wrong := range []bool{false, true} {
			seed := timeoutTestCheck()
			seed.Candidate.Entries = seed.Candidate.Entries[:2]
			seed.Control.Entries = seed.Control.Entries[:2]
			seed.Candidate.Entries[1].Request.Query = "noise=xxxxxxxx&trigger=yes"
			c := ControlledCheck{FormalCheck: FormalCheck{Candidate: seed.Candidate, Control: seed.Control, ExchangeIndex: 1, Type: model.FindingTimeout, Timeout: seed.Timeout, Runs: 3}, TimeoutPhase: phase}
			calls := 0
			rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				var out []replayer.ExchangeResult
				for _, ex := range s.Entries {
					r := replayer.ExchangeResult{Exchange: ex, RequestSent: true, StatusCode: 200, TimeoutMs: 100}
					if strings.Contains(ex.Request.Query, "trigger=yes") {
						r.Err, r.FailurePhase = context.DeadlineExceeded, phase
						if wrong && !strings.Contains(ex.Request.Query, "noise=") {
							r.FailurePhase = replayer.PhaseResponseBody
							if phase == r.FailurePhase {
								r.FailurePhase = replayer.PhaseResponseHeaders
							}
						}
					}
					out = append(out, r)
				}
				return out, nil
			}}
			result, err := NewTriager().MinimizeControlled(context.Background(), c, MinimizeOptions{MaxChecks: 3}, rep, zerolog.Nop())
			if err != nil || result.Info.Changed == wrong || calls > 27 {
				t.Fatalf("phase=%s wrong=%v result=%+v err=%v", phase, wrong, result, err)
			}
			if !wrong && (result.Info.TimeoutEvidence.Samples[1].Phase != phase || result.Check.Candidate.Entries[1].Request.Query != "trigger=yes") {
				t.Fatal("timeout criterion changed")
			}
		}
	}
	seed := timeoutTestCheck()
	c := ControlledCheck{FormalCheck: FormalCheck{Candidate: seed.Candidate, Control: seed.Control, ExchangeIndex: 1, Type: model.FindingTimeout, Timeout: seed.Timeout, Runs: 3}, TimeoutPhase: seed.Phase}
	rep := &mockReplayer{replayFn: func(ctx context.Context, _ model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	result, err := NewTriager().MinimizeControlled(context.Background(), c, MinimizeOptions{TimeLimit: time.Millisecond}, rep, zerolog.Nop())
	if !errors.Is(err, context.DeadlineExceeded) || result.Info.Changed {
		t.Fatalf("deadline=%v result=%+v", err, result)
	}
}
