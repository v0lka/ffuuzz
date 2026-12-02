package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTLSOriginUsesActualConnectionAndDefaultPort(t *testing.T) {
	for _, tc := range []struct {
		name, origin, forwarded string
		encrypted               bool
		want                    int
	}{
		{"https", "https://localhost", "", true, 204},
		{"explicit443", "https://localhost:443", "", true, 204},
		{"downgrade", "http://localhost:443", "", true, 403},
		{"forged_forwarded", "https://localhost", "https", false, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := controlAccess(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }), ServerConfig{Addr: "127.0.0.1:443"})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "http://localhost:443/api/v1/recordings", nil)
			req.RemoteAddr = "127.0.0.1:1234"
			if tc.encrypted {
				req.TLS = &tls.ConnectionState{}
			}
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("X-Forwarded-Proto", tc.forwarded)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}
func TestNetworkTokenDoesNotPermitPlaintextListener(t *testing.T) {
	s := newTestServer(t, func(c *testServerConfig) { c.Addr = "0.0.0.0:0"; c.APIToken = "synthetic-token-with-at-least-32-bytes" })
	if err := s.ListenAndServe(); err == nil {
		t.Fatal("plaintext network listener started")
	}
}
