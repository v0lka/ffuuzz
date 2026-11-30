package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type controlBodySpy struct {
	io.Reader
	closed bool
}

func (b *controlBodySpy) Close() error { b.closed = true; return nil }

func TestControlRequestClassificationPreservesBytesAndBounds(t *testing.T) {
	valid := `{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/call","params":{"name":"stop_campaign","arguments":{"campaign_id":"PRIVATE_INPUT"}}}`
	for _, tc := range []struct {
		body string
		want bool
	}{
		{valid, true}, {strings.Replace(valid, "stop_campaign", "stop_crawl", 1), true},
		{strings.Replace(valid, "stop_campaign", "stop_grpc_campaign", 1), true},
		{strings.Replace(valid, "stop_campaign", "cancel_llm_report", 1), true},
		{strings.Replace(valid, `"2.0"`, `"2\u002e0"`, 1), true},
		{strings.Replace(valid, `"method"`, `"Method"`, 1), true},
		{`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`, true},
		{strings.Replace(valid, "stop_campaign", "start_campaign", 1), false},
		{strings.Replace(valid, `"method":"tools/call"`, `"method":"tools/call","Method":"initialize"`, 1), false},
		{strings.Replace(valid, `"params":`, `"param\u017f":{},"params":`, 1), false},
		{strings.Replace(valid, `"name":"stop_campaign"`, `"name":"stop_campaign","Name":"start_campaign"`, 1), false},
		{strings.Replace(valid, `"name":"stop_campaign"`, `"name":"start_campaign","name":"stop_campaign"`, 1), false},
		{valid + " {}", false}, {valid + " PRIVATE_TRAILING", false}, {"[" + valid + "]", false},
		{strings.Repeat(" ", 64<<10) + valid, false},
	} {
		for _, unknownLength := range []bool{false, true} {
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(tc.body))
			body := &controlBodySpy{Reader: req.Body}
			req.Body = body
			if unknownLength {
				req.ContentLength = -1
			}
			w := httptest.NewRecorder()
			if got := readControlRequest(w, req); got != tc.want {
				t.Fatalf("classification: got %t want %t", got, tc.want)
			}
			if tc.want {
				data, err := io.ReadAll(req.Body)
				if err != nil || string(data) != tc.body || body.closed {
					t.Fatal("classification changed request bytes or ownership", err)
				}
				_ = req.Body.Close()
				if !body.closed {
					t.Fatal("replayed body lost its closer")
				}
			}
			if strings.Contains(w.Body.String(), "PRIVATE_") {
				t.Fatal("request contents escaped in a response")
			}
		}
	}
}

type heldHTTPProgress struct {
	progressOps
	entered chan struct{}
	release <-chan struct{}
}

type heldHTTPCancellation struct {
	analysisOps
	entered chan struct{}
	release <-chan struct{}
}

func (c heldHTTPCancellation) CancelLLMReport(ctx context.Context, _ string) (*model.LLMReport, error) {
	c.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.release:
		return &model.LLMReport{Advisory: true}, nil
	}
}

func (p heldHTTPProgress) WatchProgress(ctx context.Context, _ operations.ProgressInput, _ func(context.Context, operations.ProgressSnapshot) error) (operations.ProgressResult, error) {
	p.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return operations.ProgressResult{}, ctx.Err()
	case <-p.release:
		return operations.ProgressResult{}, nil
	}
}

func controlHTTPRequest(token, body string) *http.Request {
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
	return req
}

func httpToolResult(t *testing.T, w *httptest.ResponseRecorder) *sdk.CallToolResult {
	t.Helper()
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var reply struct{ Result *sdk.CallToolResult }
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &reply) == nil && reply.Result != nil {
			return reply.Result
		}
	}
	t.Fatal("missing tool response", w.Body.String())
	return nil
}

// Exercise the HTTP gate and SDK, with both ordinary lanes occupied.
func TestHTTPStopReserveSurvivesObserverLoad(t *testing.T) {
	s, campaigns, _, crawls := fixture(t)
	const id = "11111111-1111-1111-1111-111111111111"
	campaigns.rows[id] = model.Campaign{ID: id, Status: model.CampaignRunning}
	crawls.jobs[id] = model.CrawlJob{ID: id, Status: model.CrawlRunning}
	release := make(chan struct{})
	entered := make(chan struct{}, 20)
	s.progressOps = heldHTTPProgress{progressOps: s.progressOps, entered: entered, release: release}
	token := strings.Repeat("control-token-", 3)
	h := s.HTTP(token, []string{"https://allowed.test"})
	done := make(chan struct{}, 20)
	started := 0
	defer func() {
		close(release)
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for range started {
			select {
			case <-done:
			case <-timer.C:
				t.Error("HTTP observer did not release its slot")
				return
			}
		}
	}()
	for i := range 20 {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"watch_progress","arguments":{"kind":"campaign","id":"%s"}}}`, i+1, id)
		req := controlHTTPRequest(token, body)
		if i >= 16 {
			req.ContentLength = -1
		}
		started++
		go func() { h.ServeHTTP(httptest.NewRecorder(), req); done <- struct{}{} }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("ordinary lane was not populated", i)
		}
	}
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, controlHTTPRequest(token, body))
		return w
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":30,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"start_campaign","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"stop_campaign","Name":"start_campaign","arguments":{}}}`,
	} {
		if w := post(body); w.Code != 503 {
			t.Fatal("ordinary or ambiguous request borrowed control capacity", w.Code, w.Body.String())
		}
	}
	for _, tc := range []struct{ name, field string }{{"stop_campaign", "campaign_id"}, {"stop_crawl", "crawl_id"}} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"%s","arguments":{"%s":"%s","request_key":"http-%s"}}}`, tc.name, tc.field, id, tc.name)
		first := output(t, httpToolResult(t, post(body)))
		again := output(t, httpToolResult(t, post(body)))
		if first["id"] != again["id"] {
			t.Fatal("stop retry changed its receipt", first, again)
		}
	}
	until := time.Now().Add(time.Second)
	for {
		campaign, _ := campaigns.GetByID(context.Background(), id)
		crawl, _ := crawls.Get(context.Background(), id)
		if campaign.Status == model.CampaignStopped && crawl.Status == model.CrawlStopped {
			break
		}
		if time.Now().After(until) {
			t.Fatal("reserved stops did not reach their resources")
		}
		time.Sleep(time.Millisecond)
	}
	for _, origin := range []string{"https://foreign.test", ""} {
		req := controlHTTPRequest(token, `{"jsonrpc":"2.0","id":32,"method":"tools/call","params":{"name":"stop_campaign","arguments":{}}}`)
		want := 403
		if origin == "" {
			req.Header.Set("Authorization", "Bearer wrong-token")
			want = 401
		} else {
			req.Header.Set("Origin", origin)
		}
		body := &controlBodySpy{Reader: req.Body}
		req.Body = body
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal("control reserve bypassed access policy", w.Code)
		}
		data, _ := io.ReadAll(body)
		if len(data) == 0 {
			t.Fatal("rejected request was parsed before authorization")
		}
	}
	controlCtx, releaseControl := context.WithCancel(context.Background())
	controlEntered, controlDone := make(chan struct{}, 4), make(chan struct{}, 4)
	s.analysisOps = heldHTTPCancellation{analysisOps: s.analysisOps, entered: controlEntered, release: controlCtx.Done()}
	controls := 0
	defer func() {
		releaseControl()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for range controls {
			select {
			case <-controlDone:
			case <-timer.C:
				t.Error("control request did not release its slot")
				return
			}
		}
	}()
	controlBody := fmt.Sprintf(`{"jsonrpc":"2.0","id":33,"method":"tools/call","params":{"name":"cancel_llm_report","arguments":{"report_id":"%s"}}}`, id)
	for range 4 {
		controls++
		go func() { post(controlBody); controlDone <- struct{}{} }()
		select {
		case <-controlEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("control reserve was not populated")
		}
	}
	if w := post(controlBody); w.Code != 503 {
		t.Fatal("control reserve was unbounded", w.Code)
	}
}

func TestControlRequestReadDeadlineBoundsIncompleteBody(t *testing.T) {
	server, peer := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = peer.Close() }()
	w := &controlDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), conn: server}
	req := httptest.NewRequest("POST", "/mcp", nil)
	req.Body, req.ContentLength = io.NopCloser(server), 100
	go func() { _, _ = io.WriteString(peer, "{") }()
	done := make(chan bool, 1)
	go func() { done <- readControlRequest(w, req) }()
	select {
	case accepted := <-done:
		if accepted || w.Header().Get("Connection") != "close" || w.deadline.IsZero() || time.Now().Before(w.deadline) {
			t.Fatal("incomplete body did not retain its drain deadline")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("control upload retained its slot")
	}
}

type controlDeadlineWriter struct {
	*httptest.ResponseRecorder
	conn     net.Conn
	deadline time.Time
}

func (w *controlDeadlineWriter) SetReadDeadline(deadline time.Time) error {
	w.deadline = deadline
	return w.conn.SetReadDeadline(deadline)
}
