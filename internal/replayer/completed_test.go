package replayer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type completedTransport func(*http.Request) (*http.Response, error)

func (f completedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (brokenBody) Close() error             { return nil }

func TestCompletedObservationMatchesReturnedOutcomeOnce(t *testing.T) {
	for _, kind := range []string{"response", "body_error", "transport_error", "invalid_body", "invalid_request", "cancel_queue", "redirect"} {
		t.Run(kind, func(t *testing.T) {
			var observations []ExchangeResult
			var waits, calls int
			transport := completedTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if kind == "transport_error" {
					return nil, errors.New("no connection")
				}
				resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("body")), Request: req}
				if kind == "body_error" {
					resp.Body = brokenBody{}
				}
				if kind == "redirect" && calls == 1 {
					resp.StatusCode = 302
					resp.Header.Set("Location", "/final")
				}
				return resp, nil
			})
			rep := New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
			rep.Traffic = &TrafficPolicy{Wait: func(context.Context) error {
				waits++
				if kind == "cancel_queue" {
					return context.Canceled
				}
				return nil
			}, Completed: func(r ExchangeResult) { observations = append(observations, r) }}
			ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/original"}}
			if kind == "invalid_body" {
				ex.Request.BodyB64 = "!bad"
			}
			if kind == "invalid_request" {
				ex.Request.Method = "not a method"
			}
			got := rep.ReplayExchange(context.Background(), ex, "http://example.test", nil)
			if len(observations) != 1 {
				t.Fatalf("completed observations=%d", len(observations))
			}
			o := observations[0]
			if o.Err != got.Err || o.ContextErr != got.ContextErr || o.DurationMs != got.DurationMs || o.StatusCode != got.StatusCode || o.RequestSent != got.RequestSent || string(o.RespBody) != string(got.RespBody) || o.FailurePhase != got.FailurePhase {
				t.Fatalf("callback differs: got=%+v observation=%+v", got, o)
			}
			if kind == "redirect" && (calls != 2 || waits != 2 || got.StatusCode != 200) {
				t.Fatalf("redirect changed: calls=%d waits=%d result=%+v", calls, waits, got)
			}
			if kind == "body_error" && (got.StatusCode != 200 || !got.RequestSent || got.FailurePhase != PhaseResponseBody || !errors.Is(got.Err, io.ErrUnexpectedEOF)) {
				t.Fatal(got)
			}
			if kind == "cancel_queue" && (calls != 0 || got.RequestSent) {
				t.Fatal("cancelled queue sent HTTP")
			}
		})
	}
}

func TestCompletedObservationExcludesQueueFromLatencyAndBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var observed ExchangeResult
		rep := New(&http.Client{Transport: completedTransport(func(req *http.Request) (*http.Response, error) {
			time.Sleep(5 * time.Millisecond)
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
		}), Timeout: 20 * time.Millisecond}, zerolog.Nop())
		rep.Traffic = &TrafficPolicy{Wait: func(context.Context) error { time.Sleep(10 * time.Second); return nil }, Completed: func(r ExchangeResult) { observed = r }}
		result := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, "http://example.test", nil)
		if result.Err != nil || observed.DurationMs != 5 || observed.TimeoutMs != 20 {
			t.Fatalf("queue polluted completed observation: %+v", observed)
		}
	})
}
