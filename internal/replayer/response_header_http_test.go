package replayer_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Real HTTP preserves large accepted headers and charges their complete capture.
func TestResponseHeaderHTTPAcceptedCapture(t *testing.T) {
	value := "default-src 'self'; " + strings.Repeat("x", 256<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", value)
		w.Header().Set("Content-Length", "0")
	}))
	defer server.Close()
	transport := replayer.NewTransport(false)
	defer transport.CloseIdleConnections()
	rep := replayer.New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
	rep.Responses = replayer.NewResponseBudget(2 << 20)
	result := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if result.Err != nil || result.BodyTruncated || result.RespHeaders.Get("Content-Security-Policy") != value || rep.Responses.Used() < len(value) {
		t.Fatal("accepted header was lost or uncharged", result.Err, rep.Responses.Used())
	}
	result.Release()
	if rep.Responses.Used() != 0 {
		t.Fatal("HTTP header lease leaked")
	}
}

// Parser ceilings are explicit local limits; they cannot become negative reproduction.
func TestResponseHeaderHTTPParserLimit(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "HTTP1", true: "HTTP2"}[h2], func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if h2 && req.ProtoMajor != 2 {
					t.Error("fixture did not negotiate HTTP/2")
				}
				w.Header().Set("X-Large", strings.Repeat("x", 8<<10))
				w.Header().Set("Content-Length", "0")
			}))
			server.EnableHTTP2 = h2
			server.StartTLS()
			defer server.Close()
			transport := replayer.NewTransport(true)
			transport.MaxResponseHeaderBytes = 1024
			defer transport.CloseIdleConnections()
			rep := replayer.New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
			result := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
			defer result.Release()
			unavailable := errors.Is(result.Err, model.ErrResponseHeadersTooLarge) || h2 && errors.Is(result.Err, model.ErrResponseCaptureIncomplete)
			if !unavailable || !result.RequestSent || result.FailurePhase != model.PhaseResponseHeaders || rep.Responses.Used() != 0 || transport.MaxResponseHeaderBytes != 1024 {
				t.Fatal("parser limit lost its local provenance", result.Err, result.RequestSent, result.FailurePhase, rep.Responses.Used())
			}
		})
	}
}

// The original header-only confirmation escape must stop at the shared lease budget.
func TestResponseHeaderHTTPFormalBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := "a"
		if r.URL.RawQuery == "candidate" {
			c = "b"
		}
		w.Header().Set("Content-Security-Policy", strings.Repeat(c, 256<<10))
		w.Header().Set("Content-Length", "0")
	}))
	defer server.Close()
	transport := replayer.NewTransport(false)
	defer transport.CloseIdleConnections()
	rep := replayer.New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
	rep.Responses = replayer.NewResponseBudget(256 << 10)
	control := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/", Query: "control"}}
	candidate := model.CloneExchange(control)
	candidate.Request.Query = "candidate"
	ok, evidence, err := triage.NewTriager().ConfirmFormal(context.Background(), triage.FormalCheck{Candidate: model.RecordingSession{Entries: []model.Exchange{candidate}}, Control: model.RecordingSession{Entries: []model.Exchange{control}}, ExchangeIndex: 0, Type: model.FindingHeaderChange, RuleID: "header-test", Config: model.AnomalyConfig{DetectHeaderChanges: true}, BaseURL: server.URL, Runs: 20, Timeout: time.Second}, rep, zerolog.Nop())
	if err != nil || ok || evidence.Verdict != "comparison_limit" || rep.Responses.Used() != 0 {
		t.Fatal("headers escaped the shared budget or became a negative verdict", ok, evidence.Verdict, rep.Responses.Used(), err)
	}
}
