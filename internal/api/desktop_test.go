package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDesktopPinsHostAndRetainsResourcePolicy(t *testing.T) {
	const addr = "127.0.0.1:45321"
	key := strings.Repeat("a", 64)
	cfg := ServerConfig{Addr: addr, APIToken: key, Desktop: true}
	handler, err := controlAccess(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, origin, token string
		status              int
	}{
		{addr, "http://" + addr, key, 204},
		{addr, "", key, 204},
		{"localhost:45321", "http://localhost:45321", key, 403},
		{"127.0.0.1:45322", "", key, 403},
		{addr, "http://127.0.0.1:45322", key, 403},
		{addr, "http://localhost:45321", key, 403},
		{addr, "https://foreign.invalid", key, 403},
		{addr, "http://" + addr, "", 401},
	} {
		request := httptest.NewRequest("GET", "http://"+tc.host+"/healthz", nil)
		request.RemoteAddr = "127.0.0.1:54321"
		if tc.origin != "" {
			request.Header.Set("Origin", tc.origin)
		}
		if tc.token != "" {
			request.Header.Set("Authorization", "Bearer "+tc.token)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Errorf("host=%s origin=%s status=%d want=%d", tc.host, tc.origin, response.Code, tc.status)
		}
		if tc.status == 204 && response.Header().Get("Content-Security-Policy") != desktopContentPolicy {
			t.Fatal("desktop CSP lost")
		}
	}
}

func TestDesktopTracksMutatingRequestsUntilReturn(t *testing.T) {
	server := &Server{}
	handler := server.desktopHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		want := int64(0)
		if r.Method == http.MethodPost {
			want = 1
		}
		if server.ActiveDesktopRequests() != want {
			t.Fatal("activity does not include accepted HTTP work")
		}
	}))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/api/v1/campaigns", nil))
	}
	if server.ActiveDesktopRequests() != 0 {
		t.Fatal("activity leaked after response")
	}
}

func TestServeRejectsAnotherListenersAddress(t *testing.T) {
	listener := &desktopTestListener{}
	server := &Server{httpServer: &http.Server{Addr: "127.0.0.1:12345"}}
	if server.Serve(listener) == nil {
		t.Fatal("listener mismatch accepted")
	}
	if listener.accepted {
		t.Fatal("mismatched listener served")
	}
}

type desktopTestListener struct{ accepted bool }

func (l *desktopTestListener) Accept() (net.Conn, error) {
	l.accepted = true
	return nil, context.Canceled
}
func (*desktopTestListener) Close() error { return nil }
func (*desktopTestListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12346}
}
