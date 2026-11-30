package triage

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func timeoutTestCheck() TimeoutCheck {
	control := model.RecordingSession{Entries: []model.Exchange{
		{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}},
		{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "normal", Headers: http.Header{"X-Test": {"original"}}}},
		{RequestID: "suffix", Request: model.RequestData{Method: "GET", Path: "/unnecessary"}},
	}}
	candidate := control
	candidate.Entries = append([]model.Exchange(nil), control.Entries...)
	candidate.Entries[1] = model.CloneExchange(candidate.Entries[1])
	candidate.Entries[1].Request.Query = "trigger"
	return TimeoutCheck{Candidate: candidate, Control: control, ExchangeIndex: 1, Phase: replayer.PhaseResponseHeaders, Runs: 3, Timeout: 100 * time.Millisecond,
		ExtractionRules: []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}}}
}

func TestConfirmTimeoutKeepsSpecificRuleAndControls(t *testing.T) {
	for _, name := range []string{"confirmed", "5xx instead", "wrong phase", "wrong budget", "early timeout", "all slow", "unstable after", "control error", "half of four"} {
		t.Run(name, func(t *testing.T) {
			check := timeoutTestCheck()
			if name == "half of four" {
				check.Runs = 4
			}
			calls := 0
			contexts := map[*replayer.WorkerContext]bool{}
			rep := &mockReplayer{replayFn: func(ctx context.Context, session model.RecordingSession, _ string, wc *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				calls++
				if len(session.Entries) != 2 || len(rules) != 1 || contexts[wc] || len(wc.Variables) != 0 {
					t.Fatal("confirmation lost preparation/extraction/isolation or replayed suffix")
				}
				contexts[wc] = true
				wc.Variables["dirty"] = "yes"
				candidate := session.Entries[1].Request.Query == "trigger"
				r := replayer.ExchangeResult{Exchange: session.Entries[1], RequestSent: true, StatusCode: 200, TimeoutMs: 100}
				if candidate || name == "all slow" || (name == "unstable after" && calls == 9) {
					r.Err = context.DeadlineExceeded
					r.FailurePhase = replayer.PhaseResponseHeaders
				}
				if candidate {
					switch name {
					case "5xx instead":
						r.Err = nil
						r.StatusCode = 500
					case "wrong phase":
						r.FailurePhase = replayer.PhaseResponseBody
					case "wrong budget":
						r.TimeoutMs = 200
					case "early timeout":
						return []replayer.ExchangeResult{r}, nil
					case "half of four":
						if calls > 6 {
							r.Err = nil
						}
					}
				} else if name == "control error" {
					r.Err = errors.New("connection refused")
				}
				session.Entries[1].Request.Headers["X-Test"][0] = "changed"
				return []replayer.ExchangeResult{{Exchange: session.Entries[0], StatusCode: 200, RequestSent: true, TimeoutMs: 100}, r}, nil
			}}
			confirmed, evidence, err := NewTriager().ConfirmTimeout(context.Background(), check, rep, zerolog.Nop())
			if err != nil || confirmed != (name == "confirmed") {
				t.Fatalf("confirmed=%v evidence=%+v err=%v", confirmed, evidence, err)
			}
			if calls != check.Runs*3 || len(evidence.Samples) != calls || evidence.CompletedRuns != check.Runs {
				t.Fatalf("incomplete observations: %+v calls=%d", evidence, calls)
			}
			if check.Control.Entries[1].Request.Headers["X-Test"][0] != "original" || check.Candidate.Entries[1].Request.Headers["X-Test"][0] != "original" {
				t.Fatal("replay mutated its input")
			}
		})
	}
}

func TestConfirmTimeoutBoundsAndCancellation(t *testing.T) {
	for _, runs := range []int{1, 21} {
		check := timeoutTestCheck()
		check.Runs = runs
		calls := 0
		rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
			calls++
			r := replayer.ExchangeResult{Exchange: s.Entries[1], RequestSent: true, StatusCode: 200, TimeoutMs: 100}
			if s.Entries[1].Request.Query == "trigger" {
				r.Err = context.DeadlineExceeded
				r.FailurePhase = replayer.PhaseResponseHeaders
			}
			return []replayer.ExchangeResult{{}, r}, nil
		}}
		ok, evidence, err := NewTriager().ConfirmTimeout(context.Background(), check, rep, zerolog.Nop())
		want := 3
		if runs > 20 {
			want = 20
		}
		if err != nil || !ok || evidence.Runs != want || calls != 3*want {
			t.Fatalf("run bounds: ok=%v evidence=%+v err=%v", ok, evidence, err)
		}
	}
	check := timeoutTestCheck()
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		calls++
		if calls == 9 {
			cancel()
		}
		r := replayer.ExchangeResult{Exchange: s.Entries[1], RequestSent: true, StatusCode: 200, TimeoutMs: 100}
		if s.Entries[1].Request.Query == "trigger" {
			r.Err = context.DeadlineExceeded
			r.FailurePhase = replayer.PhaseResponseHeaders
		}
		return []replayer.ExchangeResult{{}, r}, nil
	}}
	ok, evidence, err := NewTriager().ConfirmTimeout(ctx, check, rep, zerolog.Nop())
	if ok || !errors.Is(err, context.Canceled) || evidence.Verdict != "incomplete" {
		t.Fatalf("cancelled last control confirmed: %v %+v %v", ok, evidence, err)
	}
}

func TestConfirmTimeoutRejectsInvalidControls(t *testing.T) {
	for _, name := range []string{"same request", "different prefix", "wrong target", "invalid index"} {
		t.Run(name, func(t *testing.T) {
			check := timeoutTestCheck()
			switch name {
			case "same request":
				check.Control = check.Candidate
			case "different prefix":
				check.Control.Entries[0].Request.Path = "/other-login"
			case "wrong target":
				check.Control.Entries[1].RequestID = "unrelated"
			case "invalid index":
				check.ExchangeIndex = -1
			}
			rep := &mockReplayer{replayFn: func(context.Context, model.RecordingSession, string, *replayer.WorkerContext, []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
				t.Fatal("invalid control was replayed")
				return nil, nil
			}}
			ok, evidence, err := NewTriager().ConfirmTimeout(context.Background(), check, rep, zerolog.Nop())
			if ok || err == nil || evidence.Verdict != "invalid_input" {
				t.Fatalf("invalid control accepted: %v %+v %v", ok, evidence, err)
			}
		})
	}
}
