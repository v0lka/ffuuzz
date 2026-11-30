package anomaly

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestTimeoutClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*replayer.ExchangeResult)
		want   bool
	}{
		{"wrapped response timeout", func(r *replayer.ExchangeResult) { r.Err = fmt.Errorf("outer: %w", os.ErrDeadlineExceeded) }, true},
		{"body timeout", func(r *replayer.ExchangeResult) { r.FailurePhase = replayer.PhaseResponseBody; r.StatusCode = 200 }, true},
		{"caller deadline", func(r *replayer.ExchangeResult) { r.ContextErr = context.DeadlineExceeded }, false},
		{"caller cancellation", func(r *replayer.ExchangeResult) { r.ContextErr = context.Canceled }, false},
		{"cancelled error", func(r *replayer.ExchangeResult) { r.Err = context.Canceled }, false},
		{"before send", func(r *replayer.ExchangeResult) { r.FailurePhase = replayer.PhaseBeforeRequest }, false},
		{"unwritten", func(r *replayer.ExchangeResult) { r.RequestSent = false }, false},
		{"unknown provenance", func(r *replayer.ExchangeResult) { r.FailurePhase = "" }, false},
		{"DNS after redirect", func(r *replayer.ExchangeResult) { r.Err = fmt.Errorf("wrapped: %w", &net.DNSError{IsTimeout: true}) }, false},
		{"dial after redirect", func(r *replayer.ExchangeResult) { r.Err = &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded} }, false},
		{"timeout in arbitrary text", func(r *replayer.ExchangeResult) { r.Err = errors.New("timeout.example: invalid header") }, false},
		{"deadline in arbitrary text", func(r *replayer.ExchangeResult) { r.Err = errors.New("invalid deadline parameter") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := makeResult(0, 150, context.DeadlineExceeded, []byte("partial"))
			r.TimeoutMs = 150
			tc.modify(&r)
			hits := (&TimeoutDetector{}).Detect(makeExchange("POST", "/slow"), r, nil, model.AnomalyConfig{})
			if (len(hits) == 1) != tc.want {
				t.Fatalf("hits=%+v, want=%v", hits, tc.want)
			}
			if tc.want && (hits[0].Details.TimeoutMs != 150 || hits[0].Details.ObservedMs != 150 || hits[0].Details.TimeoutPhase != r.FailurePhase || string(hits[0].ResultBody) != "partial") {
				t.Fatal("lost timeout evidence")
			}
		})
	}
}

func TestTimeoutReplayResponsePhases(t *testing.T) {
	for _, bodyPhase := range []bool{false, true} {
		t.Run(fmt.Sprint("body=", bodyPhase), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if bodyPhase {
					_, _ = w.Write([]byte("partial"))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			rep := replayer.New(&http.Client{Timeout: 80 * time.Millisecond}, zerolog.Nop())
			ex := makeExchange("GET", "/slow")
			result := rep.ReplayExchange(context.Background(), ex, server.URL, nil)
			hits := (&TimeoutDetector{}).Detect(ex, result, nil, model.AnomalyConfig{})
			phase := replayer.PhaseResponseHeaders
			if bodyPhase {
				phase = replayer.PhaseResponseBody
			}
			if len(hits) != 1 || result.FailurePhase != phase || !result.RequestSent || result.ContextErr != nil || result.TimeoutMs != 80 || result.DurationMs < 60 {
				t.Fatalf("hits=%d result=%+v", len(hits), result)
			}
			if bodyPhase && (string(result.RespBody) != "partial" || result.StatusCode != 200) {
				t.Fatal("body failure lost partial response")
			}
		})
	}
}

func TestTimeoutReplayCallerDeadlineIsNotFinding(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	ex := makeExchange("GET", "/slow")
	r := replayer.New(&http.Client{Timeout: time.Second}, zerolog.Nop()).ReplayExchange(ctx, ex, server.URL, nil)
	if !errors.Is(r.ContextErr, context.DeadlineExceeded) {
		t.Fatalf("context error=%v", r.ContextErr)
	}
	if hits := (&TimeoutDetector{}).Detect(ex, r, nil, model.AnomalyConfig{}); len(hits) != 0 {
		t.Fatalf("campaign cancellation emitted %d hits", len(hits))
	}
}

func TestReplayDurationIncludesBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		time.Sleep(60 * time.Millisecond)
		_, _ = w.Write([]byte("done"))
	}))
	defer server.Close()
	r := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), makeExchange("GET", "/slow-body"), server.URL, nil)
	if r.Err != nil || r.DurationMs < 50 || string(r.RespBody) != "done" {
		t.Fatalf("full-body duration not captured: %+v", r)
	}
}
