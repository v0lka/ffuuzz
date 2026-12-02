package mitm

import (
	"bytes"
	"context"
	"github.com/rs/zerolog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestURLSecretsAbsentFromUpstreamLog(t *testing.T) {
	const raw = "http://log-user-sentinel:log-password-sentinel@example.test/resource?token=log-query-sentinel#log-fragment-sentinel"
	var logs bytes.Buffer
	proxy := New(Config{MaxBodyBytes: 65536, Logger: zerolog.New(&logs)})
	proxy.transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &url.Error{Op: "dial", URL: raw, Err: context.DeadlineExceeded}
	}}
	req := httptest.NewRequest(http.MethodGet, raw, nil)
	before := req.URL.String()
	out := httptest.NewRecorder()
	proxy.ServeHTTP(out, req)
	if out.Code != http.StatusBadGateway {
		t.Fatalf("status=%d, want 502", out.Code)
	}
	if logs.Len() == 0 {
		t.Fatal("upstream error was not logged")
	}
	for _, secret := range []string{"log-user-sentinel", "log-password-sentinel", "log-query-sentinel", "log-fragment-sentinel"} {
		if strings.Contains(logs.String(), secret) {
			t.Error("URL secret appears in upstream log")
		}
	}
	if !strings.Contains(logs.String(), "context deadline exceeded") {
		t.Error("diagnostic cause was lost")
	}
	if req.URL.String() != before {
		t.Fatal("logging changed the request URL")
	}
}
