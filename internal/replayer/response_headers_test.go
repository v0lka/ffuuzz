package replayer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
	"golang.org/x/net/http2"
)

func headerBudgetReplay(headers http.Header, budget *ResponseBudget) *Replayer {
	rep := New(&http.Client{Transport: budgetTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: headers, Body: http.NoBody, Request: req}, nil
	})}, zerolog.Nop())
	rep.Responses = budget
	return rep
}

// A retained header-only response contends with all adapters until the shared lease ends.
func TestResponseHeadersShareBudgetAndReleaseOwnedCopies(t *testing.T) {
	value := strings.Repeat("x", 128<<10)
	headers := http.Header{"Content-Security-Policy": {value}}
	charge := (model.ExchangeResult{RespHeaders: headers}).RetainedResponseBytes()
	budget := NewResponseBudget(charge)
	first := headerBudgetReplay(headers, budget).ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, "http://target.test", nil)
	if first.Err != nil || first.BodyTruncated || budget.Used() != charge || first.RetainedResponseBytes() != charge || len(first.RespBody) != 0 {
		t.Fatalf("header-only response not charged: used=%d result=%+v", budget.Used(), first)
	}
	if unsafe.StringData(first.RespHeaders.Get("Content-Security-Policy")) == unsafe.StringData(value) {
		t.Fatal("owned capture still shares transport string storage")
	}
	headers["Content-Security-Policy"][0] = "changed"
	if first.RespHeaders.Get("Content-Security-Policy") != value {
		t.Fatal("transport map mutation changed the retained capture")
	}
	second := headerBudgetReplay(http.Header{"X-Probe": {"value"}}, budget).ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, "http://target.test", nil)
	if !errors.Is(second.Err, ErrResponseMemory) || !second.ResponseCaptureLimited() || !second.RequestSent || second.FailurePhase != PhaseResponseHeaders || second.RespHeaders != nil || second.ReleaseResponse == nil {
		t.Fatalf("second adapter bypassed header admission: %+v", second)
	}
	second.Release()
	if budget.Used() != charge {
		t.Fatal("failed admission released another response's storage")
	}
	copyResult := first
	var releases sync.WaitGroup
	releases.Go(first.Release)
	releases.Go(copyResult.Release)
	releases.Wait()
	first.Release()
	if budget.Used() != 0 || first.RespHeaders != nil || first.RespBody != nil || copyResult.RespHeaders != nil {
		t.Fatal("headers or their shared reservation survived release", budget.Used())
	}
}

// The session ceiling applies even when every successful response has an empty body.
func TestResponseHeadersRespectSessionBudget(t *testing.T) {
	budget := NewResponseBudget(2 * MaxSessionResponseMemory)
	rep := headerBudgetReplay(http.Header{"Content-Security-Policy": {strings.Repeat("x", 1<<20)}}, budget)
	session := model.RecordingSession{}
	for range 40 {
		session.Entries = append(session.Entries, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}})
	}
	results, err := rep.ReplaySession(context.Background(), session, "http://target.test", nil, nil)
	if err != nil || len(results) >= 40 || len(results) < 2 || !errors.Is(results[len(results)-1].Err, ErrResponseMemory) || budget.Used() > MaxSessionResponseMemory {
		t.Fatal("session headers escaped the existing ceiling", len(results), budget.Used(), err)
	}
	for _, result := range results {
		if len(result.RespBody) != 0 {
			t.Fatal("fixture unexpectedly retained a body")
		}
	}
	model.ReleaseExchangeResults(results)
	if budget.Used() != 0 {
		t.Fatal("session header storage leaked", budget.Used())
	}
}

func TestResponseHeadersChargeContainersBeforeClone(t *testing.T) {
	headers := http.Header{"X-Empty": make([]string, 10000)}
	budget := NewResponseBudget(64 << 10)
	capture := (&Replayer{Responses: budget}).readResponse(context.Background(), headers, http.NoBody)
	defer capture.release()
	if !errors.Is(capture.err, ErrResponseMemory) || capture.headers != nil || budget.Used() != 0 {
		t.Fatal("empty value slots bypassed admission", capture.err, budget.Used())
	}
	emptyBudget := NewResponseBudget(0)
	empty := (&Replayer{Responses: emptyBudget}).readResponse(context.Background(), http.Header{}, http.NoBody)
	empty.release()
	if !errors.Is(empty.err, ErrResponseMemory) || empty.headers != nil || emptyBudget.Used() != 0 {
		t.Fatal("an allocated empty map bypassed header admission")
	}
}

// Full headers remain valid extraction input when only the body reached its cap.
func TestResponseHeadersPreserveExtractionAcrossBodyTruncation(t *testing.T) {
	client := &http.Client{Transport: budgetTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/setup" {
			return &http.Response{StatusCode: 200, Header: http.Header{"X-Token": {"fresh-token"}}, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", (8<<20)+1))), Request: req}, nil
		}
		if req.URL.Path != "/fresh-token" {
			t.Error("complete header extraction was lost", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	})}
	rep := New(client, zerolog.Nop())
	worker := NewWorkerContext(0, zerolog.Nop())
	worker.Client = client
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/setup"}}, {Request: model.RequestData{Method: "GET", Path: "/{{token}}"}}}}
	results, err := rep.ReplaySession(context.Background(), session, "http://target.test", worker, []ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.+)"}})
	if err != nil || len(results) != 2 || !results[0].BodyTruncated || results[0].Err != nil || worker.Variables["token"] != "fresh-token" {
		t.Fatal("body-only truncation changed header extraction", len(results), worker.Variables, err)
	}
	model.ReleaseExchangeResults(results)
	if rep.Responses.Used() != 0 {
		t.Fatal("header extraction retained raw response storage")
	}
}

func TestResponseHeadersRefusalCannotExtractPartialValues(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: budgetTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Token": {"new-token"}, "Content-Security-Policy": {strings.Repeat("x", 2<<10)}}, Body: http.NoBody, Request: req}, nil
	})}
	rep := New(client, zerolog.Nop())
	rep.Responses = NewResponseBudget(1024)
	worker := NewWorkerContext(0, zerolog.Nop())
	worker.Client, worker.Variables["token"] = client, "previous-token"
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/setup"}}, {Request: model.RequestData{Method: "GET", Path: "/{{token}}"}}}}
	results, err := rep.ReplaySession(context.Background(), session, "http://target.test", worker, []ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.+)"}})
	if err != nil || len(results) != 1 || calls != 1 || !errors.Is(results[0].Err, ErrResponseMemory) || results[0].RespHeaders != nil || worker.Variables["token"] != "previous-token" {
		t.Fatal("refused headers leaked a partial token or allowed another send", calls, worker.Variables, err)
	}
	model.ReleaseExchangeResults(results)
	if rep.Responses.Used() != 0 {
		t.Fatal("refused header capture leaked")
	}
}

type headerFailureReader func([]byte) (int, error)

func (f headerFailureReader) Read(p []byte) (int, error) { return f(p) }

// Cancellation and body failures transfer their already owned headers to the caller's lease.
func TestResponseHeadersReleaseAfterBodyErrorOrCancellation(t *testing.T) {
	for _, cancelRead := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelRead), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reader := headerFailureReader(func(p []byte) (int, error) {
				p[0] = 'x'
				if cancelRead {
					cancel()
					return 1, nil
				}
				return 1, io.ErrUnexpectedEOF
			})
			budget := NewResponseBudget(64 << 10)
			capture := (&Replayer{Responses: budget}).readResponse(ctx, http.Header{"X-Probe": {"owned"}}, reader)
			want := error(io.ErrUnexpectedEOF)
			if cancelRead {
				want = context.Canceled
			}
			if !errors.Is(capture.err, want) || capture.headers.Get("X-Probe") != "owned" || budget.Used() <= cap(capture.body) {
				t.Fatal("failure lost its header lease", capture.err, budget.Used())
			}
			capture.release()
			capture.release()
			if budget.Used() != 0 {
				t.Fatal("failure leaked header/body storage", budget.Used())
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	budget := NewResponseBudget(64 << 10)
	capture := (&Replayer{Responses: budget}).readResponse(ctx, http.Header{"X-Probe": {"owned"}}, http.NoBody)
	capture.release()
	if !errors.Is(capture.err, context.Canceled) || capture.headers != nil || budget.Used() != 0 {
		t.Fatal("cancelled capture reserved headers")
	}
}

func TestResponseHeadersCloneDoesNotPinSubstringStorage(t *testing.T) {
	backing := strings.Repeat("x", 1<<20)
	key, value := backing[:8], backing[100:108]
	copy := cloneResponseHeaders(http.Header{key: {value}})
	for k, values := range copy {
		if k != key || values[0] != value || unsafe.StringData(k) == unsafe.StringData(key) || unsafe.StringData(values[0]) == unsafe.StringData(value) {
			t.Fatal("small capture retained its large source allocation")
		}
	}
}

// Only diagnostics generated by local parsing ceilings are tagged as capture limits.
func TestResponseHeaderLimitClassification(t *testing.T) {
	for _, test := range []struct {
		err   error
		limit bool
	}{
		{fmt.Errorf("net/http: server response headers exceeded %d bytes; aborted", 1024), true},
		{http2.StreamError{StreamID: 1, Code: http2.ErrCodeProtocol, Cause: errors.New("http2: response header list larger than advertised limit")}, true},
		{http2.StreamError{StreamID: 1, Code: http2.ErrCodeProtocol, Cause: errors.New("header list too large")}, true},
		{http2.StreamError{StreamID: 1, Code: http2.ErrCodeProtocol, Cause: errors.New("received from peer")}, false},
		{http2.StreamError{StreamID: 1, Code: http2.ErrCodeCancel, Cause: errors.New("header list too large")}, false},
		{errors.New("invalid header value: server response headers exceeded 1024 bytes; aborted"), false},
		{errors.New("header list too large"), false},
		{errors.New("http: suspiciously long trailer after chunked body"), true},
		{errors.New("http: unexpected EOF reading trailer"), false},
		{syscall.ECONNRESET, false}, {io.EOF, false}, {context.DeadlineExceeded, false},
	} {
		wrapped := &url.Error{Op: "Get", URL: "http://target.test", Err: fmt.Errorf("transport: %w", test.err)}
		classified := responseHeaderLimitError(wrapped)
		if errors.Is(classified, model.ErrResponseHeadersTooLarge) != test.limit || !errors.Is(classified, test.err) {
			t.Fatalf("wrong local/target classification: %v -> %v", wrapped, classified)
		}
	}
	for _, code := range []http2.ErrCode{http2.ErrCodeProtocol, http2.ErrCodeCompression} {
		protocol := responseHeaderLimitError(http2.ConnectionError(code))
		if !errors.Is(protocol, model.ErrResponseCaptureIncomplete) || errors.Is(protocol, model.ErrResponseHeadersTooLarge) {
			t.Fatal("ambiguous HTTP/2 parsing failure was mislabelled as a proven header limit", protocol)
		}
	}
}

func TestResponseHeaderTransportCapPreservesExistingAcceptance(t *testing.T) {
	previous := http.DefaultTransport.(*http.Transport).MaxResponseHeaderBytes
	transport := NewTransport(false)
	defer transport.CloseIdleConnections()
	if transport.MaxResponseHeaderBytes != 10<<20 || http.DefaultTransport.(*http.Transport).MaxResponseHeaderBytes != previous {
		t.Fatal("header parser cap changed the shared default or existing acceptance")
	}
}
