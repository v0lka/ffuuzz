package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestControlAccessRejectsUntrustedRequestsBeforeHandlers(t *testing.T) {
	key := strings.Repeat("private-token-", 3)
	for _, tc := range []struct {
		name, bind, token, host, peer string
		headers                       map[string]string
		origins                       []string
		status                        int
	}{
		{name: "local", status: 204},
		{name: "same_origin", headers: map[string]string{"Origin": "http://localhost:8081"}, status: 204},
		{name: "foreign_origin", headers: map[string]string{"Origin": "https://attacker.example"}, status: 403},
		{name: "null_origin", headers: map[string]string{"Origin": "null"}, status: 403},
		{name: "other_port", headers: map[string]string{"Origin": "http://localhost:9999"}, status: 403},
		{name: "rebinding_host", host: "attacker.example:8081", status: 403},
		{name: "wrong_host_port", host: "localhost:9999", status: 403},
		{name: "foreign_peer_spoofs_forwarded", peer: "192.0.2.1:1234", headers: map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Forwarded-Host": "localhost:8081"}, status: 403},
		{name: "foreign_referrer", headers: map[string]string{"Referer": "https://attacker.example/"}, status: 403},
		{name: "cross_site_no_origin", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, status: 403},
		{name: "explicit_dev_origin", headers: map[string]string{"Origin": "http://localhost:5173"}, origins: []string{"http://localhost:5173"}, status: 204},
		{name: "ipv6_peer", host: "[::1]:8081", peer: "[::1]:1234", status: 204},
		{name: "network_missing_token", bind: "0.0.0.0:8081", token: key, status: 401},
		{name: "network_wrong_token", bind: "0.0.0.0:8081", token: key, headers: map[string]string{"Authorization": "Bearer wrong"}, status: 401},
		{name: "network_valid_token", bind: "0.0.0.0:8081", token: key, peer: "192.0.2.1:1234", headers: map[string]string{"Authorization": "Bearer " + key}, status: 204},
		{name: "network_browser", bind: "0.0.0.0:8081", token: key, host: "ffuuzz.example", origins: []string{"https://ffuuzz.example"}, headers: map[string]string{"Authorization": "Bearer " + key, "Origin": "https://ffuuzz.example"}, status: 204},
		{name: "network_host_cannot_authorize_origin", bind: "0.0.0.0:8081", token: key, host: "attacker.example", headers: map[string]string{"Authorization": "Bearer " + key, "Origin": "http://attacker.example"}, status: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.bind == "" {
				tc.bind = "127.0.0.1:8081"
			}
			if tc.host == "" {
				tc.host = "localhost:8081"
			}
			if tc.peer == "" {
				tc.peer = "127.0.0.1:1234"
			}
			calls := 0
			handler, err := controlAccess(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(204) }), ServerConfig{Addr: tc.bind, APIToken: tc.token, APIOrigins: tc.origins})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "http://"+tc.host+"/api/v1/campaigns/id/start", nil)
			req.RemoteAddr = tc.peer
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body)
			}
			if (calls == 1) != (tc.status == 204) {
				t.Fatal("denied request reached action handler")
			}
			if strings.Contains(w.Body.String(), key) {
				t.Fatal("token in response")
			}
		})
	}
}

func TestActualServerGuardsRESTAndKeepsMCPAuthenticationIndependent(t *testing.T) {
	key := strings.Repeat("rest-private-", 3)
	mcpKey := strings.Repeat("mcp-private-", 3)
	var calls atomic.Int64
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Addr = "127.0.0.1:0"
		cfg.APIToken = key
		cfg.MCPHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+mcpKey {
				w.WriteHeader(401)
				return
			}
			calls.Add(1)
			w.WriteHeader(204)
		})
	})
	target := httptest.NewServer(s.httpServer.Handler)
	defer target.Close()
	for _, tc := range []struct {
		path, token, origin string
		status              int
	}{
		{"/healthz", "", "", 401}, {"/metrics", "", "", 401}, {"/api/v1/recordings", "", "", 401},
		{"/healthz", key, "", 200}, {"/healthz", key, "https://attacker.example", 403},
		{"/mcp", key, "", 401}, {"/mcp", mcpKey, "", 204},
	} {
		req, err := http.NewRequest("GET", target.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		resp, err := target.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Errorf("%s status=%d want=%d", tc.path, resp.StatusCode, tc.status)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("MCP credential boundary changed")
	}
}

func TestUnsafeNetworkServerRefusesToListen(t *testing.T) {
	s := newTestServer(t, func(c *testServerConfig) { c.Addr = "0.0.0.0:0" })
	if err := s.ListenAndServe(); err == nil {
		t.Fatal("network listener started without credentials")
	}
	w := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings", nil))
	if w.Code != 503 {
		t.Fatal("misconfigured handler did not fail closed")
	}
}
