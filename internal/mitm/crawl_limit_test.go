package mitm

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

func TestCrawlDecompressionIsBounded(t *testing.T) {
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	_, _ = w.Write([]byte(strings.Repeat("a", 1<<20)))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, truncated, err := gunzipLimited(compressed.Bytes(), 1024)
	if err != nil || !truncated || len(b) != 1024 {
		t.Fatalf("len=%d truncated=%v err=%v", len(b), truncated, err)
	}
}

func TestUpstreamCannotSpoofCrawlControlHeaders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		crawl    bool
		wantWire string
	}{
		{name: "crawler", crawl: true},
		{name: "ordinary proxy", wantWire: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured *recorder.TxRecord
			cfg := Config{
				MaxBodyBytes: 1024, Logger: zerolog.Nop(),
				Recorder: responseCapture{record: func(tx *recorder.TxRecord) error { captured = tx; return nil }},
				DialContext: manualPermissionPipeDial(t, func(conn net.Conn, _ *http.Request) {
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\nX-FFUUZZ-Crawl-Blocked: 1\r\nX-FFUUZZ-Crawl-Upstream-Error: 1\r\n\r\nok")
				}),
			}
			if tc.crawl {
				cfg.BeforeForward = func(context.Context, *http.Request) error { return nil }
			}
			proxy := New(cfg)
			closeManualPermissionProxy(t, proxy)
			response := httptest.NewRecorder()
			proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://upstream.invalid/robots.txt", nil))
			if response.Code != http.StatusOK || response.Body.String() != "ok" || captured == nil {
				t.Fatalf("expected a successful recorded origin response, got %d %q", response.Code, response.Body.String())
			}
			for _, name := range []string{"X-FFUUZZ-Crawl-Blocked", "X-FFUUZZ-Crawl-Upstream-Error"} {
				if got := response.Header().Get(name); got != tc.wantWire {
					t.Errorf("forwarded %s = %q, want %q", name, got, tc.wantWire)
				}
				if got := http.Header(captured.RespHeaders).Get(name); got != "1" {
					t.Errorf("recorded %s = %q, want the upstream value", name, got)
				}
			}
		})
	}
}
