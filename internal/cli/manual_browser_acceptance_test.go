package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Explicit opt-in opens installed Chrome with a new private profile, never a user's profile.
func TestLivePackagedManualChrome(t *testing.T) {
	if os.Getenv("FFUUZZ_REAL_CHROME_TESTS") != "1" {
		t.Skip("set FFUUZZ_REAL_CHROME_TESTS=1 to open installed Google Chrome")
	}
	contents := os.Getenv("FFUUZZ_DESKTOP_TEST_CONTENTS")
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || !filepath.IsAbs(contents) || filepath.Base(contents) != "Contents" {
		t.Fatal("real Chrome acceptance requires macOS arm64 and explicit packaged Contents")
	}
	var outsideHits, invalidTLSHits atomic.Int64
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { outsideHits.Add(1) }))
	defer outside.Close()
	invalidTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { invalidTLSHits.Add(1) }))
	defer invalidTLS.Close()
	streamReady := make(chan struct{})
	releaseStream := sync.OnceFunc(func() { close(streamReady) })
	defer releaseStream()
	reports := make(chan map[string]bool, 1)
	mux := http.NewServeMux()
	target := httptest.NewServer(mux)
	defer target.Close()
	f := newDesktopAcceptanceFixture(t, contents)
	// Chrome needs the login keychain in the real macOS home. The explicit
	// desktop profile, database and Chrome user-data directory remain disposable.
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		t.Fatal("real Chrome acceptance requires the signed-in macOS home")
	}
	for i, value := range f.env {
		if strings.HasPrefix(value, "HOME=") {
			f.env[i] = "HOME=" + home
		}
	}
	p := f.start(t, false)
	p.ready(t)
	var availability model.BrowserAvailability
	p.request(t, http.MethodGet, "/api/v1/browser-capture/availability", nil, "", 200, &availability)
	if !availability.Available || availability.Code != "AVAILABLE" {
		t.Fatalf("installed Chrome was not accepted: %s", availability.Code)
	}
	t.Logf("installed Google Chrome %s; packaged backend; fresh managed PostgreSQL/profile", availability.Version)
	// Real public TLS needs no test CA installation or certificate-verification bypass.
	const trustedHTTPS = "https://example.com/"
	addresses, _ := json.Marshal(map[string]string{"outside": outside.URL, "invalid": invalidTLS.URL, "control": p.origin, "trusted": trustedHTTPS})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>FFUUZZ isolated browser acceptance</title>
<h1>FFUUZZ browser check</h1><p id="status">Checking recording, streaming and scope…</p>
<script>const targets=%s;
(async()=>{const result={};const options={cache:'no-store',credentials:'omit',referrerPolicy:'no-referrer'};const fetchBounded=(url,init={})=>fetch(url,{...options,...init,signal:AbortSignal.timeout(15000)});
try{result.wire=(await (await fetchBounded('/api/a%%2Fb?x=1&x=2',options)).text())==='wire';}catch{}
try{result.post=(await (await fetchBounded('/post',{...options,method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sample:'benign'})})).text())==='posted';}catch{}
try{result.large=(await (await fetchBounded('/large',options)).arrayBuffer()).byteLength===163840;}catch{}
try{const reader=(await fetchBounded('/stream',options)).body.getReader();const first=await reader.read();result.stream=!first.done&&new TextDecoder().decode(first.value).includes('first');await fetchBounded('/stream-ready',options);while(!(await reader.read()).done){}}catch{}
try{await fetchBounded(targets.trusted,{...options,mode:'no-cors'});result.https=true;}catch{}
for(const name of ['outside','invalid','control']){try{await fetchBounded(targets[name],{...options,mode:'no-cors'});}catch{}}
document.querySelector('#status').textContent=Object.values(result).filter(Boolean).length===5?'Checks finished; FFUUZZ is validating saved traffic.':'A browser check failed.';
await fetchBounded('/done',{...options,method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(result)});
})();</script>`, addresses)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/api/a%2Fb?x=1&x=2" {
			http.Error(w, "wire URL changed", 400)
			return
		}
		_, _ = io.WriteString(w, "wire")
	})
	mux.HandleFunc("/post", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
		if r.Method != "POST" || string(body) != `{"sample":"benign"}` {
			http.Error(w, "unexpected fixture body", 400)
			return
		}
		_, _ = io.WriteString(w, "posted")
	})
	mux.HandleFunc("/large", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, strings.Repeat("x", 160<<10)) })
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-streamReady:
			_, _ = io.WriteString(w, "data: last\n\n")
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	})
	mux.HandleFunc("/stream-ready", func(w http.ResponseWriter, _ *http.Request) { releaseStream(); w.WriteHeader(204) })
	mux.HandleFunc("/done", func(w http.ResponseWriter, r *http.Request) {
		var result map[string]bool
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&result) == nil {
			select {
			case reports <- result:
			default:
			}
		}
		w.WriteHeader(204)
	})
	id := uuid.NewString()
	config := model.BrowserCaptureConfig{ID: id, TargetURL: target.URL + "/", AllowedOrigins: []string{invalidTLS.URL, p.origin, "https://example.com"}}
	var accepted model.BrowserCaptureSession
	p.request(t, http.MethodPost, "/api/v1/browser-capture/sessions", config, "", 202, &accepted)
	var result map[string]bool
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	progress := time.NewTicker(5 * time.Second)
	defer progress.Stop()
	for result == nil {
		select {
		case result = <-reports:
		case <-progress.C:
			var state model.BrowserCaptureSession
			p.request(t, http.MethodGet, "/api/v1/browser-capture/sessions/"+id, nil, "", 200, &state)
			t.Logf("capture progress: status=%s reason=%s requests=%d saved=%d blocked=%d last=%s %s", state.Status, state.Reason, state.Stats.Requests, state.Stats.Saved, state.Stats.Blocked, state.LastBlockedReason, state.LastBlockedOrigin)
			if state.CompletedAt != nil {
				t.Fatal("browser session ended before completing its fixture")
			}
		case <-deadline.C:
			t.Fatal("real Chrome did not finish the fixture")
		}
	}
	for _, check := range []string{"wire", "post", "large", "stream", "https"} {
		if !result[check] {
			t.Errorf("browser check failed: %s", check)
		}
	}
	if outsideHits.Load() != 0 || invalidTLSHits.Load() != 0 {
		t.Error("scope or upstream TLS policy was bypassed", outsideHits.Load(), invalidTLSHits.Load())
	}
	// Give the final response capture time to commit before an explicit user-style Stop.
	var page model.BrowserCaptureRecordingsPage
	productEventually(t, func() bool {
		p.request(t, http.MethodGet, "/api/v1/browser-capture/sessions/"+id+"/recordings?limit=50", nil, "", 200, &page)
		for _, item := range page.Items {
			if item.Path == "/done" {
				return true
			}
		}
		return false
	})
	var state model.BrowserCaptureSession
	p.request(t, http.MethodPost, "/api/v1/browser-capture/sessions/"+id+"/stop", nil, "", 202, &state)
	productEventually(t, func() bool {
		p.request(t, http.MethodGet, "/api/v1/browser-capture/sessions/"+id, nil, "", 200, &state)
		return state.CompletedAt != nil && !state.FinalizationPending
	})
	if state.Status != "completed" || !state.ProcessExited || !state.ProfileRemoved || state.Stats.InFlight != 0 || state.Stats.Blocked == 0 {
		t.Fatalf("real Chrome did not stop and clean its private profile: status=%s reason=%s exited=%t removed=%t saved=%d blocked=%d", state.Status, state.Reason, state.ProcessExited, state.ProfileRemoved, state.Stats.Saved, state.Stats.Blocked)
	}
	profiles, err := filepath.Glob(filepath.Join(f.root, "tmp", "ffuuzz-manual-browser-*"))
	if err != nil || len(profiles) != 0 {
		t.Fatal("browser temporary profile remained after confirmed Stop")
	}
	p.request(t, http.MethodGet, "/api/v1/browser-capture/sessions/"+id+"/recordings?limit=50", nil, "", 200, &page)
	seen := map[string]bool{}
	for _, item := range page.Items {
		if item.Origin == p.origin || item.Origin == outside.URL {
			t.Fatal("a protected or out-of-scope origin entered the saved corpus")
		}
		if item.RecordingID == nil {
			t.Fatal("fresh capture unexpectedly contains a tombstone")
		}
		var entries operations.RecordingEntryPage
		p.request(t, http.MethodGet, "/api/v1/recordings/"+*item.RecordingID+"/entries?limit=1&max_body_bytes=65536", nil, "", 200, &entries)
		if len(entries.Items) != 1 {
			t.Fatal("manual capture did not create independent exchanges")
		}
		exchange := entries.Items[0]
		switch item.Path {
		case "/api/a%2Fb":
			seen["wire"] = exchange.Request.Query == "x=1&x=2" && exchange.Response.Status == 200
		case "/post":
			body, _ := base64.StdEncoding.DecodeString(exchange.Request.BodyB64)
			seen["post"] = exchange.Request.Method == "POST" && string(body) == `{"sample":"benign"}`
		case "/large":
			body, _ := base64.StdEncoding.DecodeString(exchange.Response.BodyB64)
			seen["large"] = exchange.Response.BodyTruncated && len(body) == 64<<10
		case "/stream":
			body, _ := base64.StdEncoding.DecodeString(exchange.Response.BodyB64)
			seen["stream"] = strings.Contains(string(body), "data: first") && strings.Contains(string(body), "data: last")
		}
		if item.Origin == "https://example.com:443" && exchange.Response.Status == 200 {
			seen["https"] = true
		}
	}
	for _, check := range []string{"wire", "post", "large", "stream", "https"} {
		if !seen[check] {
			t.Error("durable capture check failed", check)
		}
	}
	t.Logf("confirmed real browser capture: saved=%d blocked=%d truncated=%d; owned process exited and profile removed", state.Stats.Saved, state.Stats.Blocked, state.Stats.Truncated)
	p.shutdown(t)
	f.requirePGStopped(t)
	restarted := f.start(t, false)
	restarted.ready(t)
	restarted.request(t, http.MethodPost, "/api/v1/browser-capture/sessions", config, "", 202, &accepted)
	if accepted.Status != state.Status || accepted.StartedAt == nil || state.StartedAt == nil || !accepted.StartedAt.Equal(*state.StartedAt) {
		t.Fatal("same session identity relaunched or changed history after restart")
	}
	restarted.request(t, http.MethodGet, "/api/v1/browser-capture/sessions/"+id+"/recordings?limit=50", nil, "", 200, &page)
	if int64(len(page.Items)) != state.Stats.Saved || page.HasMore {
		t.Fatal("restart lost durable capture provenance")
	}
	restarted.shutdown(t)
	f.requirePGStopped(t)
}
