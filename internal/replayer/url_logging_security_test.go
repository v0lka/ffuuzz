package replayer

import (
	"bytes"
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"testing"
)

type securityLogRoundTripper func(*http.Request) (*http.Response, error)

func (f securityLogRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type securityLogBody struct {
	err  error
	read bool
}

func (b *securityLogBody) Read(p []byte) (int, error) {
	if b.read {
		return 0, io.EOF
	}
	b.read = true
	return copy(p, "partial body"), b.err
}
func (b *securityLogBody) Close() error { return nil }
func TestURLSecretsAbsentFromReplayBodyLog(t *testing.T) {
	const base = "http://log-user-sentinel:log-password-sentinel@example.test"
	const raw = base + "/resource?token=log-query-sentinel"
	cause := &url.Error{Op: "read", URL: raw, Err: io.ErrUnexpectedEOF}
	var logs bytes.Buffer
	var captured *http.Request
	client := &http.Client{Transport: securityLogRoundTripper(func(req *http.Request) (*http.Response, error) {
		captured = req
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &securityLogBody{err: cause}, Request: req}, nil
	})}
	replay := New(client, zerolog.New(&logs).Level(zerolog.DebugLevel))
	result := replay.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{
		Method: http.MethodGet, Path: "/resource", Query: "token=log-query-sentinel",
	}}, base, nil)
	if result.Err != cause || !errors.Is(result.Err, io.ErrUnexpectedEOF) {
		t.Fatal("caller error changed")
	}
	if result.FailurePhase != PhaseResponseBody || string(result.RespBody) != "partial body" {
		t.Fatal("response body handling changed")
	}
	if logs.Len() == 0 {
		t.Fatal("read error was not logged")
	}
	for _, secret := range []string{"log-user-sentinel", "log-password-sentinel", "log-query-sentinel"} {
		if strings.Contains(logs.String(), secret) {
			t.Error("URL secret appears in body error log")
		}
	}
	if captured == nil || captured.URL.Query().Get("token") != "log-query-sentinel" {
		t.Fatal("sent URL changed")
	}
	if captured.URL.User.Username() != "log-user-sentinel" {
		t.Fatal("sent credentials changed")
	}
	if cause.URL != raw {
		t.Fatal("logging changed original URL error")
	}
}

// Diagnostics retain transport provenance while keeping both sent input and errors intact.
func TestURLSecretsAbsentFromReplayTransportLog(t *testing.T) {
	for _, sent := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_write", true: "after_write"}[sent], func(t *testing.T) {
			const base = "http://log-user-sentinel:log-password-sentinel@example.test"
			const raw = base + "/resource?token=log-query-sentinel"
			cause := &url.Error{Op: "read", URL: raw, Err: io.ErrUnexpectedEOF}
			var logs bytes.Buffer
			calls := 0
			client := &http.Client{Transport: securityLogRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Query().Get("token") != "log-query-sentinel" || req.URL.User.Username() != "log-user-sentinel" {
					t.Fatal("diagnostics changed the sent URL")
				}
				if sent {
					httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				}
				return nil, cause
			})}
			rep := New(client, zerolog.New(&logs).Level(zerolog.DebugLevel))
			result := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{
				Method: http.MethodGet, Path: "/resource", Query: "token=log-query-sentinel",
			}}, base, nil)
			wantPhase := PhaseBeforeRequest
			if sent {
				wantPhase = PhaseResponseHeaders
			}
			if !errors.Is(result.Err, cause) || result.RequestSent != sent || result.FailurePhase != wantPhase || calls != 1 {
				t.Fatal("diagnostics changed failure provenance or retried a request")
			}
			if !strings.Contains(logs.String(), "replay request failed") || !strings.Contains(logs.String(), wantPhase) {
				t.Fatal("transport failure diagnostics missing")
			}
			for _, secret := range []string{"log-user-sentinel", "log-password-sentinel", "log-query-sentinel"} {
				if strings.Contains(logs.String(), secret) {
					t.Error("URL secret appears in transport error log")
				}
			}
			if cause.URL != raw {
				t.Fatal("logging changed the original URL error")
			}
		})
	}
}
