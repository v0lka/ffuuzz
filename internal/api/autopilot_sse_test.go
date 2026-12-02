package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/gin-gonic/gin"
)

func TestAutopilotAPIUsesExistingAccessForCommandsAndStreams(t *testing.T) {
	key := strings.Repeat("api-private-", 3)
	var calls atomic.Int32
	f := &autopilotAPIFixture{
		command: func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error) {
			calls.Add(1)
			return contract.AutopilotCommandResult{Accepted: true}, nil
		},
		observe: func(context.Context, string, int64) (*contract.AutopilotObservation, error) {
			calls.Add(1)
			return &contract.AutopilotObservation{Snapshot: contract.AutopilotSnapshot{Task: contract.AutopilotTask{State: contract.Cancelled}}}, nil
		},
	}
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Addr = "127.0.0.1:8081"
		cfg.APIToken = key
		cfg.Autopilot = f
	})
	for _, path := range []string{"stop", "stream"} {
		for _, tc := range []struct {
			token, origin string
			status        int
		}{
			{"", "", 401}, {key, "https://foreign.example", 403}, {key, "http://localhost:8081", 200},
		} {
			method := "GET"
			want := tc.status
			if path == "stop" {
				method = "POST"
				if want == 200 {
					want = 202
				}
			}
			before := calls.Load()
			request := httptest.NewRequest(method, "http://localhost:8081/api/v1/autopilot/tasks/"+autopilotTestID+"/"+path, nil)
			request.RemoteAddr = "127.0.0.1:1234"
			request.Header.Set("Idempotency-Key", autopilotTestKey)
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			out := httptest.NewRecorder()
			s.httpServer.Handler.ServeHTTP(out, request)
			if out.Code != want || (calls.Load() > before) != (want < 300) || strings.Contains(out.Body.String(), key) {
				t.Fatal(path, out.Code, calls.Load(), out.Body.String())
			}
		}
	}
}

func TestAutopilotSSEFrameHasBoundedBackpressure(t *testing.T) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	writer := &blockedSSEWriter{Conn: server, headers: make(http.Header)}
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequest("GET", "/", nil)
	s := newTestServer(t)
	done := make(chan error, 1)
	go func() { done <- s.sendAutopilotObservation(ctx, &contract.AutopilotObservation{Watermark: 8}) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("blocked task observer completed without a reader")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("task observer retained an unbounded writer")
	}
	if writer.deadline.IsZero() {
		t.Fatal("no task frame deadline")
	}
}

func TestAutopilotStreamShutdownReleasesObserverWithoutTaskCommand(t *testing.T) {
	entered := make(chan struct{})
	f := &autopilotAPIFixture{observe: func(ctx context.Context, _ string, _ int64) (*contract.AutopilotObservation, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	done := make(chan struct{})
	go func() {
		defer close(done)
		autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/stream", "")
	}()
	<-entered
	s.cancelStreams()
	select {
	case <-done:
		if len(s.streamSlots) != 0 {
			t.Fatal("shutdown retained the observer slot")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not release task observation")
	}
}

func TestAutopilotStreamLastEventIDValidation(t *testing.T) {
	var calls atomic.Int32
	f := &autopilotAPIFixture{observe: func(_ context.Context, _ string, after int64) (*contract.AutopilotObservation, error) {
		calls.Add(1)
		if after != 17 {
			t.Error("Last-Event-ID not applied", after)
		}
		return &contract.AutopilotObservation{Snapshot: contract.AutopilotSnapshot{Task: contract.AutopilotTask{State: contract.Completed}}, Watermark: 17}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	for _, item := range []struct {
		query   string
		headers []string
		want    int
	}{
		{"", []string{"17"}, 200}, {"?after=17", []string{"17"}, 200}, {"?after=16", []string{"17"}, 400}, {"", []string{"17", "17"}, 400}, {"?after=%zz", nil, 400},
	} {
		request := httptest.NewRequest("GET", "/api/v1/autopilot/tasks/"+autopilotTestID+"/stream"+item.query, nil)
		for _, value := range item.headers {
			request.Header.Add("Last-Event-ID", value)
		}
		out := httptest.NewRecorder()
		s.router.ServeHTTP(out, request)
		if out.Code != item.want {
			t.Fatal(item.query, item.headers, out.Code, out.Body.String())
		}
	}
	if calls.Load() != 2 {
		t.Fatal("bad cursor reached observation", calls.Load())
	}
}
