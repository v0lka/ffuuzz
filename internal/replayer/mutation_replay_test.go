package replayer_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestDecodedSubstitutionsReachServerWithoutCascading(t *testing.T) {
	original := []byte("\x00\xff{{token}}|{{unknown}}|{{id}}")
	var received []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
		if r.URL.Path != "/users/42" || r.Header.Get("Authorization") != "Bearer {{id}}" || r.ContentLength != int64(len(received)) {
			t.Error("wire substitution or length mismatch")
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	wc := replayer.NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["token"] = "{{id}}"
	wc.Variables["id"] = "42"
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/users/{{id}}", BodyB64: base64.StdEncoding.EncodeToString(original), Headers: http.Header{"Authorization": {"Bearer {{token}}"}, "Content-Length": {"1"}}}}
	rep := replayer.New(nil, zerolog.Nop())
	result := rep.ReplayExchange(context.Background(), ex, server.URL, wc)
	want := []byte("\x00\xff{{id}}|{{unknown}}|42")
	if result.Err != nil || !bytes.Equal(received, want) || result.Exchange.Request.BodyB64 != base64.StdEncoding.EncodeToString(want) {
		t.Fatalf("result=%+v body=%q", result, received)
	}
	if ex.Request.BodyB64 != base64.StdEncoding.EncodeToString(original) || ex.Request.Headers["Authorization"][0] != "Bearer {{token}}" {
		t.Fatal("replay mutated the corpus")
	}
}

func TestReplayRejectsUnusableBodyBeforeSending(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, request := range []model.RequestData{
		{BodyB64: "not_base64"}, {BodyB64: "eA==", BodyTruncated: true},
		{BodyB64: strings.Repeat("A", base64.StdEncoding.EncodedLen(model.MaxHTTPRequestBytes)+1)},
	} {
		request.Method, request.Path = "POST", "/"
		result := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), model.Exchange{Request: request}, server.URL, nil)
		if result.Err == nil || result.RequestSent || result.FailurePhase != replayer.PhaseBeforeRequest {
			t.Fatalf("unusable body sent: %+v", result)
		}
	}
	wc := replayer.NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["large"] = strings.Repeat("x", model.MaxHTTPRequestBytes+1)
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/", BodyB64: base64.StdEncoding.EncodeToString([]byte("{{large}}"))}}
	if result := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, server.URL, wc); result.Err == nil || result.RequestSent {
		t.Fatal("unbounded substitution was sent")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid body reached server")
	}
}

func TestConflictingHeadersSentExactlyOverHTTPAndTLS(t *testing.T) {
	for _, secure := range []bool{false, true} {
		for seed := int64(0); seed < 4; seed++ {
			ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/probe", BodyB64: base64.StdEncoding.EncodeToString([]byte("abc")), Headers: http.Header{"X-Probe": {"one", "two"}}}}
			mutator := &mutate.HeaderMutator{AllowMalformed: true, EnabledOps: []string{"conflicting"}}
			result := mutator.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
			if result.Status != mutate.MutationApplied || len(result.Changes) < 2 || result.Exchange.Request.HTTP1Framing == "" {
				t.Fatal("missing framing metadata")
			}
			client := &http.Client{Timeout: time.Second}
			var tlsConfig *tls.Config
			if secure {
				certificateServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
				tlsConfig = certificateServer.TLS.Clone()
				client.Transport = certificateServer.Client().Transport.(*http.Transport).Clone()
				certificateServer.Close()
			}
			url, wire := framingServer(t, result.Exchange.Request.HTTP1Framing, tlsConfig, 0)
			var started, sent, responses, waits atomic.Int64
			rep := replayer.New(client, zerolog.Nop())
			rep.Traffic = &replayer.TrafficPolicy{Wait: func(context.Context) error { waits.Add(1); return nil }, Observe: func(e replayer.RequestEvent) {
				if e.Started {
					started.Add(1)
				}
				if e.Sent {
					sent.Add(1)
				}
				if e.Response {
					responses.Add(1)
				}
			}}
			outcome := rep.ReplayExchange(context.Background(), result.Exchange, url, nil)
			if outcome.Err != nil || outcome.StatusCode != 302 || !outcome.RequestSent || started.Load() != 1 || sent.Load() != 1 || responses.Load() != 1 || waits.Load() != 1 {
				t.Fatalf("secure=%t result=%+v accounting=%d/%d/%d/%d", secure, outcome, started.Load(), sent.Load(), responses.Load(), waits.Load())
			}
			got := <-wire
			expected := "Content-Length: 3\r\nContent-Length: 4\r\n"
			tail := "\r\n\r\nabc"
			if result.Exchange.Request.HTTP1Framing == "content_length_transfer_encoding" {
				expected = "Content-Length: 3\r\n"
				tail = "\r\n\r\n3\r\nabc\r\n0\r\n\r\n"
				if !strings.Contains(got, "Transfer-Encoding: chunked\r\n") {
					t.Fatal("chunked header disappeared")
				}
			}
			if !strings.Contains(got, expected) || !strings.HasSuffix(got, tail) || !strings.Contains(got, "Connection: close\r\n") || strings.Count(got, "POST /probe HTTP/1.1") != 1 {
				t.Fatalf("framing was normalized: %q", got)
			}
			if ex.Request.HTTP1Framing != "" || http.Header(ex.Request.Headers).Get("Content-Length") != "" {
				t.Fatal("mutated source recording")
			}
		}
	}
}

func TestRawFramingTimeoutAndGateCancellation(t *testing.T) {
	mode := "conflicting_content_length"
	url, _ := framingServer(t, mode, nil, 150*time.Millisecond)
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/probe", BodyB64: "YWJj", HTTP1Framing: mode, Headers: http.Header{"Content-Length": {"3", "4"}}}}
	rep := replayer.New(&http.Client{Timeout: 40 * time.Millisecond}, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{}
	result := rep.ReplayExchange(context.Background(), ex, url, nil)
	if !result.RequestSent || result.FailurePhase != replayer.PhaseResponseHeaders || !errors.Is(result.Err, context.DeadlineExceeded) {
		t.Fatalf("wrong timeout provenance: %+v", result)
	}
	rep.Traffic.Wait = func(context.Context) error { return context.Canceled }
	result = rep.ReplayExchange(context.Background(), ex, url, nil)
	if result.RequestSent || result.Err == nil || result.FailurePhase != replayer.PhaseBeforeRequest {
		t.Fatalf("cancelled probe sent: %+v", result)
	}
}

func framingServer(t *testing.T, mode string, tlsConfig *tls.Config, delay time.Duration) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	scheme := "http"
	if tlsConfig != nil {
		listener = tls.NewListener(listener, tlsConfig)
		scheme = "https"
	}
	t.Cleanup(func() { _ = listener.Close() })
	wire := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		reader := bufio.NewReader(conn)
		var raw strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			raw.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		n := 3
		if mode == "content_length_transfer_encoding" {
			n = len("3\r\nabc\r\n0\r\n\r\n")
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(reader, body); err != nil {
			return
		}
		raw.Write(body)
		wire <- raw.String()
		time.Sleep(delay)
		// A redirect must be retained without making a second framing request.
		_, _ = io.WriteString(conn, "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 302 Found\r\nLocation: /other\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	}()
	return scheme + "://" + listener.Addr().String(), wire
}
