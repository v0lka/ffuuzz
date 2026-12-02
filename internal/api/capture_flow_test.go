package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

// A failed capture stays visible without replacing the upstream response.
func TestLiveProxyCaptureFailureReachesControlAPI(t *testing.T) {
	for name, cause := range map[string]error{"database": errors.New("write acknowledgement missing"), "quota": model.ErrStorageLimit} {
		t.Run(name, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("upstream response")) }))
			defer target.Close()
			rec := recorder.NewDBRecorder(captureInserter{err: cause}, nil, zerolog.Nop())
			proxy := mitm.New(mitm.Config{Recorder: rec, MaxBodyBytes: 4096, Logger: zerolog.Nop(), ForwardTimeout: time.Second})
			listener := httptest.NewServer(proxy)
			defer listener.Close()
			proxyURL, err := url.Parse(listener.URL)
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
			resp, err := client.Get(target.URL)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != "upstream response" {
				t.Fatal("capture failure changed response", err, string(body))
			}
			// Draining joins the recorder call before requesting its terminal counters.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := proxy.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Capture = rec })
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/capture-status", nil))
			var status model.CaptureStatus
			if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || status.Attempted != 1 || status.Saved != 0 || status.Failed != 1 || status.InFlight != 0 {
				t.Fatal(w.Code, status)
			}
			if name == "quota" && status.Failures.StorageLimit != 1 {
				t.Fatal(status)
			}
		})
	}
}
