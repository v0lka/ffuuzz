package replayer_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
	"golang.org/x/net/http2"
)

// net.Pipe exercises the real HTTP parser and transport without opening a TCP port.
func headerWireReplay(t *testing.T, reply func(io.Writer, *http.Request), headerCap int64) *replayer.Replayer {
	t.Helper()
	transport := replayer.NewTransport(false)
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = headerCap
	var serving sync.WaitGroup
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		serving.Go(func() {
			defer func() { _ = server.Close() }()
			_ = server.SetDeadline(time.Now().Add(3 * time.Second))
			req, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				t.Error("wire fixture could not read request", err)
				return
			}
			defer func() { _ = req.Body.Close() }()
			reply(server, req)
		})
		return client, nil
	}
	t.Cleanup(func() { transport.CloseIdleConnections(); serving.Wait() })
	return replayer.New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
}

func TestResponseHeaderWireAcceptedAndLimited(t *testing.T) {
	value := strings.Repeat("x", 256<<10)
	for _, cap := range []int64{10 << 20, 1024} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			rep := headerWireReplay(t, func(w io.Writer, _ *http.Request) {
				_, _ = fmt.Fprintf(w, "HTTP/1.1 200 OK\r\nContent-Security-Policy: %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", value)
			}, cap)
			rep.Responses = replayer.NewResponseBudget(2 << 20)
			result := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, "http://target.test", nil)
			if !result.RequestSent {
				t.Fatal("real HTTP write was not observed")
			}
			if cap == 1024 {
				if !errors.Is(result.Err, model.ErrResponseHeadersTooLarge) || result.FailurePhase != model.PhaseResponseHeaders || rep.Responses.Used() != 0 {
					t.Fatal("parser cap became an ordinary target error", result.Err, result.FailurePhase, rep.Responses.Used())
				}
			} else if result.Err != nil || result.RespHeaders.Get("Content-Security-Policy") != value || rep.Responses.Used() < len(value) {
				t.Fatal("real accepted header was changed or uncharged", result.Err, rep.Responses.Used())
			}
			result.Release()
			if rep.Responses.Used() != 0 {
				t.Fatal("wire response leaked its lease")
			}
		})
	}
}

// A post-body trailer parsing limit is local capture exhaustion, not target failure.
func TestResponseHeaderWireTrailerAndFormalBudget(t *testing.T) {
	for _, trailer := range []bool{false, true} {
		t.Run(fmt.Sprint(trailer), func(t *testing.T) {
			rep := headerWireReplay(t, func(w io.Writer, req *http.Request) {
				if trailer && req.URL.RawQuery == "candidate" {
					_, _ = fmt.Fprintf(w, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X-Large\r\nConnection: close\r\n\r\n1\r\nx\r\n0\r\nX-Large: %s\r\n\r\n", strings.Repeat("x", 8<<10))
					return
				}
				value := "default-src 'self'"
				if !trailer {
					value = strings.Repeat("x", 256<<10)
				}
				_, _ = fmt.Fprintf(w, "HTTP/1.1 200 OK\r\nContent-Security-Policy: %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", value)
			}, 10<<20)
			rep.Responses = replayer.NewResponseBudget(256 << 10)
			control := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/", Query: "control"}}
			candidate := model.CloneExchange(control)
			candidate.Request.Query = "candidate"
			if trailer {
				result := rep.ReplayExchange(context.Background(), candidate, "http://target.test", nil)
				if !errors.Is(result.Err, model.ErrResponseHeadersTooLarge) || result.FailurePhase != model.PhaseResponseBody || !result.RequestSent || !result.ResponseCaptureLimited() {
					t.Fatal("trailer limit lost its capture provenance", result.Err, result.FailurePhase)
				}
				result.Release()
			}
			ok, evidence, err := triage.NewTriager().ConfirmFormal(context.Background(), triage.FormalCheck{Candidate: model.RecordingSession{Entries: []model.Exchange{candidate}}, Control: model.RecordingSession{Entries: []model.Exchange{control}}, ExchangeIndex: 0, Type: model.FindingHeaderChange, RuleID: "header-test", Config: model.AnomalyConfig{DetectHeaderChanges: true}, BaseURL: "http://target.test", Runs: 20, Timeout: time.Second}, rep, zerolog.Nop())
			if err != nil || ok || evidence.Verdict != "comparison_limit" || rep.Responses.Used() != 0 {
				t.Fatal("wire capture exhaustion became a target verdict", ok, evidence.Verdict, rep.Responses.Used(), err)
			}
		})
	}
}

// HTTP/2 headers and trailers exercise the typed local-limit path over real frames.
func TestResponseHeaderWireHTTP2Limits(t *testing.T) {
	for _, valueBytes := range []int{0, 1500, 8 << 10} {
		for _, trailer := range []bool{false, true} {
			t.Run(fmt.Sprintf("%t/%d", trailer, valueBytes), func(t *testing.T) {
				var serving sync.WaitGroup
				transport := replayer.NewTransport(false)
				transport.Proxy = nil
				transport.MaxResponseHeaderBytes = 1024
				transport.Protocols = &http.Protocols{}
				transport.Protocols.SetUnencryptedHTTP2(true)
				transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
					client, server := net.Pipe()
					_ = client.SetDeadline(time.Now().Add(3 * time.Second))
					_ = server.SetDeadline(time.Now().Add(3 * time.Second))
					serving.Go(func() {
						defer func() { _ = server.Close() }()
						handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
							if req.URL.RawQuery != "candidate" {
								w.WriteHeader(200)
								return
							}
							values := []string{strings.Repeat("x", valueBytes)}
							if valueBytes == 0 {
								// Many short fields cross the list cap without hitting HPACK's string cap.
								values = make([]string, 8)
								for i := range values {
									values[i] = strings.Repeat("x", 200)
								}
							}
							if trailer {
								w.Header().Set("Trailer", "X-Large")
								w.WriteHeader(200)
								_, _ = w.Write([]byte("x"))
								w.Header()["X-Large"] = values
							} else {
								w.Header()["X-Large"] = values
								w.WriteHeader(200)
							}
						})
						// Direct net.Pipe serving is required to exercise HTTP/2 wire limits.
						//nolint:staticcheck // SA1019: the replacement server API requires a listener.
						(&http2.Server{}).ServeConn(server, &http2.ServeConnOpts{Handler: handler})
					})
					return client, nil
				}
				t.Cleanup(func() { transport.CloseIdleConnections(); serving.Wait() })
				rep := replayer.New(&http.Client{Transport: transport, Timeout: time.Second}, zerolog.Nop())
				control := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/", Query: "control"}}
				candidate := model.CloneExchange(control)
				candidate.Request.Query = "candidate"
				result := rep.ReplayExchange(context.Background(), candidate, "http://target.test", nil)
				phase := model.PhaseResponseHeaders
				if trailer {
					phase = model.PhaseResponseBody
				}
				wantError, wantVerdict := model.ErrResponseHeadersTooLarge, "comparison_limit"
				if valueBytes != 0 {
					wantError, wantVerdict = model.ErrResponseCaptureIncomplete, "incomplete"
				}
				if !errors.Is(result.Err, wantError) || !result.RequestSent || result.FailurePhase != phase {
					t.Fatal("HTTP/2 local limit lost its provenance", result.Err, result.RequestSent, result.FailurePhase)
				}
				result.Release()
				ok, evidence, err := triage.NewTriager().ConfirmFormal(context.Background(), triage.FormalCheck{Candidate: model.RecordingSession{Entries: []model.Exchange{candidate}}, Control: model.RecordingSession{Entries: []model.Exchange{control}}, ExchangeIndex: 0, Type: model.FindingHeaderChange, RuleID: "header-test", Config: model.AnomalyConfig{DetectHeaderChanges: true}, BaseURL: "http://target.test", Runs: 3, Timeout: time.Second}, rep, zerolog.Nop())
				if err != nil || ok || evidence.Verdict != wantVerdict || rep.Responses.Used() != 0 {
					t.Fatal("HTTP/2 local limit became a target verdict", evidence.Verdict, rep.Responses.Used(), err)
				}
			})
		}
	}
}
