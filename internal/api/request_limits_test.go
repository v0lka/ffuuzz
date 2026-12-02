package api

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

func TestBoundedJSONRejectsBeforeSideEffects(t *testing.T) {
	const id = "33333333-3333-3333-3333-333333333333"
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Findings = &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
			t.Fatal("invalid input reached finding storage")
			return nil, nil
		}}
		cfg.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) {
			t.Fatal("invalid input reached recording storage")
			return nil, nil
		}}
		cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
			t.Fatal("invalid input reached campaign storage")
			return nil, nil
		}}
	})
	defer func() { _ = s.Shutdown(context.Background()) }()
	for _, route := range []struct{ method, path string }{
		{"POST", "/campaigns"}, {"POST", "/campaigns/quick"},
		{"POST", "/campaigns/" + id}, {"POST", "/campaigns/" + id + "/recordings"},
		{"POST", "/findings/" + id + "/reproduce"}, {"PUT", "/config"},
	} {
		for _, tc := range []struct {
			body   string
			status int
		}{
			{strings.Repeat(" ", maxJSONRequestBytes+1), 413},
			{"{}" + strings.Repeat(" ", maxJSONRequestBytes), 413},
			{"{} {}", 400}, {"{} PRIVATE_TRAILING", 400},
		} {
			req := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader(tc.body))
			req.ContentLength = -1
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != tc.status || strings.Contains(w.Body.String(), "PRIVATE_") {
				t.Fatalf("%s %s: %d %s", route.method, route.path, w.Code, w.Body.String())
			}
		}
	}
}

func TestReproductionDefaultsAndMalformedInput(t *testing.T) {
	const id = "33333333-3333-3333-3333-333333333333"
	for _, tc := range []struct {
		body         string
		status, runs int
	}{
		{"", 202, 3}, {" ", 202, 3}, {"{}", 202, 3}, {"{\"runs\":2}", 202, 2},
		{"not json", 400, 0}, {"{\"runs\":", 400, 0}, {"{\"runs\":\"3\"}", 400, 0},
		{"null", 400, 0}, {"{}", 202, 3}, {"{\"runs\":0}", 422, 0},
		{"{\"runs\":21}", 422, 0}, {"{\"runs\":2} {}", 400, 0},
	} {
		calls := 0
		s := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Findings = &mockFindingStore{
				getByIDFn: func(context.Context, string) (*model.Finding, error) { return &model.Finding{ID: id}, nil },
				updateReproduceStatusFn: func(_ context.Context, _, status string, runs int) error {
					calls++
					if status != "ENQUEUED" || runs != tc.runs {
						t.Error("changed reproduction", status, runs)
					}
					return nil
				},
			}
		})
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/findings/"+id+"/reproduce", strings.NewReader(tc.body)))
		if w.Code != tc.status || (calls == 1) != (tc.status == 202) {
			t.Fatal(tc.body, w.Code, calls, w.Body.String())
		}
		_ = s.Shutdown(context.Background())
	}
}

func TestBodyReadDeadlineRejectsSlowJSON(t *testing.T) {
	router := gin.New()
	router.POST("/", func(c *gin.Context) {
		var in map[string]any
		if bindJSON(c, &in, false, "INVALID_BODY") {
			c.Status(204)
		}
	})
	server := httptest.NewServer(limitRequestBodies(router, 100*time.Millisecond))
	defer server.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprint(conn, "POST / HTTP/1.1\r\nHost: fixture\r\nContent-Type: application/json\r\nContent-Length: 20\r\nConnection: close\r\n\r\n{")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 408 {
		t.Fatal(response.StatusCode)
	}
}

func TestBodyDeadlineDoesNotLimitStreamingResponse(t *testing.T) {
	server := httptest.NewServer(limitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data [2]byte
		for {
			_, err := r.Body.Read(data[:])
			if err != nil {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		_, _ = w.Write([]byte("complete"))
	}), 20*time.Millisecond))
	defer server.Close()
	response, err := server.Client().Post(server.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
}

func TestBodyDeadlineAlsoBoundsDrainingRejectedRequests(t *testing.T) {
	server := httptest.NewServer(limitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }), 100*time.Millisecond))
	defer server.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprint(conn, "POST / HTTP/1.1\r\nHost: fixture\r\nContent-Length: 20\r\n\r\n{")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal("rejected request kept waiting for its body", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 401 {
		t.Fatal(response.StatusCode)
	}
}

func TestControlListenerBoundsBodiesBeforeHandlers(t *testing.T) {
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Addr = "127.0.0.1:0" })
	defer func() { _ = s.Shutdown(context.Background()) }()
	req := httptest.NewRequest("POST", "http://localhost/api/v1/campaigns", strings.NewReader("{}"))
	req.ContentLength = maxControlBodyBytes + 1
	w := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(w, req)
	if w.Code != 413 {
		t.Fatal(w.Code, w.Body.String())
	}
}
