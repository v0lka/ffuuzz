package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/store"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type browserProxyGate struct {
	allowed map[string]bool
	calls   atomic.Int64
	blocked atomic.Int64
	upgrade atomic.Int64
}

func browserProxyReserveFixturePort(context.Context, string, int) (bool, error) {
	return true, nil
}

func (g *browserProxyGate) authorize(ctx context.Context, request *http.Request) error {
	g.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	origin, err := browsercapture.Origin(request.URL)
	if err != nil || !g.allowed[origin] {
		g.blocked.Add(1)
		return errors.New("fixture scope denied")
	}
	if request.Header.Get("Upgrade") != "" {
		g.upgrade.Add(1)
		g.blocked.Add(1)
		return errors.New("fixture upgrade denied")
	}
	return nil
}

func browserProxyConfig(t *testing.T, target string, extra ...string) (model.BrowserCaptureConfig, *browserProxyGate) {
	t.Helper()
	cfg, err := browsercapture.Normalize(model.BrowserCaptureConfig{ID: uuid.NewString(), TargetURL: target, AllowedOrigins: extra})
	if err != nil {
		t.Fatal(err)
	}
	gate := &browserProxyGate{allowed: make(map[string]bool)}
	for _, origin := range cfg.AllowedOrigins {
		gate.allowed[origin] = true
	}
	return cfg, gate
}

func browserProxyCertStore(t *testing.T) *store.CertStore {
	t.Helper()
	cs, err := store.NewCertStore(config.CertCacheConfig{MemoryOnly: true}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func closeBrowserProxy(t *testing.T, endpoint *browsercapture.Endpoint) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := endpoint.Close(ctx); err != nil {
			t.Error("proxy did not join its handlers", err)
		}
	})
}

func browserProxyClient(t *testing.T, endpoint *browsercapture.Endpoint, cs *store.CertStore) *http.Client {
	t.Helper()
	proxyURL, err := url.Parse(endpoint.URL)
	if err != nil || proxyURL.Scheme != "http" || proxyURL.Hostname() != "127.0.0.1" {
		t.Fatal("manual proxy is not a private loopback endpoint", endpoint.URL, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cs.RootCAPEM()) {
		t.Fatal("manual proxy CA unavailable")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func browserProxyBody(t *testing.T, response *http.Response, err error) []byte {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func browserProxyCaptured(t *testing.T, captures <-chan model.Exchange) model.Exchange {
	t.Helper()
	select {
	case exchange := <-captures:
		return exchange
	case <-time.After(3 * time.Second):
		t.Fatal("manual response was not captured")
		return model.Exchange{}
	}
}

func TestBrowserCaptureProxyFullHTTPAndStartupContextOwnership(t *testing.T) {
	body := bytes.Repeat([]byte{0, 255, 'a', '\n'}, 33000)
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		input, err := io.ReadAll(request.Body)
		if err != nil || !bytes.Equal(input, body) || request.RequestURI != "/a%2Fb?x=1&x=2" || request.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("manual request bytes, URL or authentication changed", len(input), request.RequestURI, err)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	defer target.Close()
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, target.URL)
	captures := make(chan model.Exchange, 1)
	var admissions atomic.Int64
	start, cancel := context.WithCancel(context.Background())
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), func(ctx context.Context) (func(), error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		admissions.Add(1)
		return func() {}, nil
	}, nil, browserProxyReserveFixturePort)(start, cfg, gate.authorize, func(exchange model.Exchange, _ *url.URL) error { captures <- exchange; return nil })
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	closeBrowserProxy(t, endpoint)
	cancel()
	client := browserProxyClient(t, endpoint, cs)
	request, _ := http.NewRequest(http.MethodPost, target.URL+"/a%2Fb?x=1&x=2", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer fixture")
	response, err := client.Do(request)
	delivered := browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusOK || !bytes.Equal(delivered, body) || response.ContentLength != int64(len(body)) {
		t.Fatal("manual capture truncated the client response", response.StatusCode, len(delivered), response.ContentLength)
	}
	exchange := browserProxyCaptured(t, captures)
	input, inputErr := base64.StdEncoding.DecodeString(exchange.Request.BodyB64)
	output, outputErr := base64.StdEncoding.DecodeString(exchange.Response.BodyB64)
	if inputErr != nil || outputErr != nil || len(input) != 64<<10 || len(output) != 64<<10 || !bytes.Equal(input, body[:64<<10]) || !bytes.Equal(output, body[:64<<10]) || !exchange.Request.BodyTruncated || !exchange.Response.BodyTruncated {
		t.Fatal("manual capture limit or retained bytes changed", len(input), len(output), inputErr, outputErr)
	}
	if exchange.Request.Path != "/a%2Fb" || exchange.Request.Query != "x=1&x=2" || http.Header(exchange.Request.Headers).Get("Authorization") != "Bearer fixture" || hits.Load() != 1 || gate.calls.Load() != 1 || admissions.Load() != 1 {
		t.Fatal("manual proxy did not retain the accepted request", exchange.Request, hits.Load(), gate.calls.Load(), admissions.Load())
	}
}

func TestBrowserCaptureProxyScopeRedirectAndUnsupportedUpgrade(t *testing.T) {
	var outside atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { outside.Add(1); w.WriteHeader(http.StatusOK) }))
	defer foreign.Close()
	var reached atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		reached.Add(1)
		http.Redirect(w, request, foreign.URL+"/private", http.StatusFound)
	}))
	defer target.Close()
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, target.URL)
	captures := make(chan model.Exchange, 4)
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort)(context.Background(), cfg, gate.authorize, func(exchange model.Exchange, _ *url.URL) error { captures <- exchange; return nil })
	if err != nil {
		t.Fatal(err)
	}
	closeBrowserProxy(t, endpoint)
	client := browserProxyClient(t, endpoint, cs)
	response, err := client.Get(target.URL + "/redirect")
	_ = browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusForbidden || reached.Load() != 1 || outside.Load() != 0 || gate.blocked.Load() != 1 {
		t.Fatal("redirect escaped manual scope", response.StatusCode, reached.Load(), outside.Load(), gate.blocked.Load())
	}
	if capture := browserProxyCaptured(t, captures); capture.Response.Status != http.StatusFound {
		t.Fatal("accepted redirect was not retained", capture.Response.Status)
	}
	response, err = client.Get(foreign.URL + "/direct")
	_ = browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusForbidden || outside.Load() != 0 {
		t.Fatal("direct out-of-scope request reached the target")
	}
	request, _ := http.NewRequest(http.MethodGet, target.URL+"/socket", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	response, err = client.Do(request)
	_ = browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusForbidden || gate.upgrade.Load() != 1 || gate.blocked.Load() != 3 || reached.Load() != 1 {
		t.Fatal("unsupported upgrade was hidden from the session gate", response.StatusCode, gate.upgrade.Load(), gate.blocked.Load(), reached.Load())
	}
	proxyURL, _ := url.Parse(endpoint.URL)
	conn, err := net.DialTimeout("tcp", proxyURL.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT forbidden.invalid:443 HTTP/1.1\r\nHost: forbidden.invalid:443\r\n\r\n")
	connectResponse, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	_ = connectResponse.Body.Close()
	if connectResponse.StatusCode != http.StatusForbidden || gate.blocked.Load() != 4 {
		t.Fatal("CONNECT bypassed manual scope", connectResponse.StatusCode, gate.blocked.Load())
	}
}

func TestBrowserCaptureProxySSEProgressRemainsStreaming(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	first, last := "data: first\n\n", "data: last\n\n"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, last)
		case <-request.Context().Done():
		}
	}))
	defer target.Close()
	defer unblock()
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, target.URL)
	captures := make(chan model.Exchange, 1)
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort)(context.Background(), cfg, gate.authorize, func(exchange model.Exchange, _ *url.URL) error { captures <- exchange; return nil })
	if err != nil {
		t.Fatal(err)
	}
	closeBrowserProxy(t, endpoint)
	client := browserProxyClient(t, endpoint, cs)
	response, err := client.Get(target.URL + "/events")
	if err != nil {
		t.Fatal("first SSE event was buffered", err)
	}
	defer func() { _ = response.Body.Close() }()
	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatal("SSE progress changed", line, err)
	}
	select {
	case <-captures:
		t.Fatal("stream was finalized before upstream completion")
	default:
	}
	unblock()
	rest, err := io.ReadAll(reader)
	if err != nil || line+string(rest) != first+last {
		t.Fatal("SSE stream was truncated", string(rest), err)
	}
	if captured := browserProxyCaptured(t, captures); captured.Response.BodyTruncated {
		t.Fatal("complete SSE capture marked incomplete")
	}
}

func TestBrowserCaptureProxyBlocksProtectedResolvedControlPorts(t *testing.T) {
	var hits atomic.Int64
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusOK) }))
	defer control.Close()
	u, _ := url.Parse(control.URL)
	port, _ := strconv.Atoi(u.Port())
	localhost := "http://localhost:" + u.Port()
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, control.URL, localhost)
	var captured atomic.Int64
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, []int{port}, browserProxyReserveFixturePort)(context.Background(), cfg, gate.authorize, func(ex model.Exchange, _ *url.URL) error {
		if ex.Response.Status != 0 || !ex.Response.BodyTruncated {
			t.Error("blocked destination acquired a target response", ex.Response)
		}
		captured.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	closeBrowserProxy(t, endpoint)
	client := browserProxyClient(t, endpoint, cs)
	for _, target := range []string{control.URL, localhost} {
		response, err := client.Get(target + "/private")
		_ = browserProxyBody(t, response, err)
		if response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusBadGateway {
			t.Fatal("control listener was not blocked", target, response.StatusCode)
		}
	}
	if hits.Load() != 0 || captured.Load() != 2 || gate.calls.Load() != 2 {
		t.Fatal("resolved loopback control address reached the listener", hits.Load(), captured.Load(), gate.calls.Load())
	}
}

func TestBrowserCaptureProxyCloseJoinsHandlersAfterObserverTimeout(t *testing.T) {
	for _, phase := range []string{"gate", "capture"} {
		t.Run(phase, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "4")
				_, _ = io.WriteString(w, "done")
			}))
			defer target.Close()
			cs := browserProxyCertStore(t)
			cfg, permission := browserProxyConfig(t, target.URL)
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			gate := func(ctx context.Context, request *http.Request) error {
				if phase == "gate" {
					close(entered)
					<-release
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				return permission.authorize(ctx, request)
			}
			var persisted atomic.Int64
			endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort)(context.Background(), cfg, gate, func(model.Exchange, *url.URL) error {
				if phase == "capture" {
					close(entered)
					<-release
				}
				persisted.Add(1)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			closeBrowserProxy(t, endpoint)
			client := browserProxyClient(t, endpoint, cs)
			requestDone := make(chan struct{})
			go func() {
				defer close(requestDone)
				response, err := client.Get(target.URL)
				if err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("fixture did not enter", phase)
			}
			observer, cancel := context.WithCancel(context.Background())
			cancel()
			if err := endpoint.Close(observer); !errors.Is(err, context.Canceled) {
				t.Fatal("observer cancellation lost", err)
			}
			joined := make(chan error, 1)
			go func() {
				ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
				defer done()
				joined <- endpoint.Close(ctx)
			}()
			select {
			case err := <-joined:
				t.Fatal("close returned before an admitted handler", phase, err)
			case <-time.After(30 * time.Millisecond):
			}
			unblock()
			if err := <-joined; err != nil {
				t.Fatal("background cleanup did not finish", err)
			}
			select {
			case <-requestDone:
			case <-time.After(time.Second):
				t.Fatal("client handler leaked")
			}
			if phase == "capture" && persisted.Load() != 1 || phase == "gate" && persisted.Load() != 0 {
				t.Fatal("close lost or admitted a late writer", phase, persisted.Load())
			}
			proxyURL, _ := url.Parse(endpoint.URL)
			if connection, err := net.DialTimeout("tcp", proxyURL.Host, time.Second); err == nil {
				_ = connection.Close()
				t.Fatal("closed endpoint still accepts connections")
			}
		})
	}
}

func TestBrowserCaptureProxyCanceledPreparationDoesNotListen(t *testing.T) {
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, "http://fixture.invalid/")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort)(ctx, cfg, gate.authorize, func(model.Exchange, *url.URL) error { return nil })
	if !errors.Is(err, context.Canceled) || endpoint != nil {
		t.Fatal("canceled preparation created a listener", endpoint, err)
	}
}

func TestBrowserCaptureProxyTrustedHTTPSAndRejectsInvalidUpstreamTLS(t *testing.T) {
	const child = "FFUUZZ_BROWSER_CAPTURE_PROXY_TLS_CHILD"
	if os.Getenv(child) != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, binary, "-test.run=^TestBrowserCaptureProxyTrustedHTTPSAndRejectsInvalidUpstreamTLS$", "-test.count=1")
		debug := os.Getenv("GODEBUG")
		if debug != "" {
			debug += ","
		}
		debug += "x509usefallbackroots=1"
		command.Env = append(os.Environ(), child+"=1", "GODEBUG="+debug)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated HTTPS fixture failed: %v\n%s", err, output)
		}
		return
	}
	var goodHits, badHits atomic.Int64
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { goodHits.Add(1); _, _ = io.WriteString(w, "secure") }))
	defer good.Close()
	badCS := browserProxyCertStore(t)
	badLeaf, err := badCS.GetCertFor("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	bad := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { badHits.Add(1); w.WriteHeader(http.StatusOK) }))
	bad.TLS = &tls.Config{Certificates: []tls.Certificate{badLeaf}, MinVersion: tls.VersionTLS12}
	bad.StartTLS()
	defer bad.Close()
	// Trust affects only this isolated fixture process, never the user's keychain.
	upstreamRoots := x509.NewCertPool()
	upstreamRoots.AddCert(good.Certificate())
	x509.SetFallbackRoots(upstreamRoots)
	cs := browserProxyCertStore(t)
	cfg, gate := browserProxyConfig(t, good.URL, bad.URL)
	captures := make(chan model.Exchange, 2)
	endpoint, err := browserCaptureProxyFactory(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort)(context.Background(), cfg, gate.authorize, func(exchange model.Exchange, _ *url.URL) error { captures <- exchange; return nil })
	if err != nil {
		t.Fatal(err)
	}
	closeBrowserProxy(t, endpoint)
	client := browserProxyClient(t, endpoint, cs)
	response, err := client.Get(good.URL + "/private%2Froute?")
	body := browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusOK || string(body) != "secure" || goodHits.Load() != 1 {
		t.Fatal("trusted HTTPS fixture failed", response.StatusCode, string(body), goodHits.Load())
	}
	capture := browserProxyCaptured(t, captures)
	if capture.Request.Path != "/private%2Froute" || !capture.Request.ForceQuery {
		t.Fatal("HTTPS URL bytes changed", capture.Request)
	}
	goodURL, _ := url.Parse(good.URL)
	leaf, err := cs.GetCertFor(goodURL.Hostname())
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
	if len(endpoint.SPKI) != 1 || endpoint.SPKI[0] != base64.StdEncoding.EncodeToString(hash[:]) {
		t.Fatal("manual endpoint did not retain the trusted leaf SPKI", endpoint.SPKI)
	}
	response, err = client.Get(bad.URL + "/private")
	_ = browserProxyBody(t, response, err)
	if response.StatusCode != http.StatusBadGateway || badHits.Load() != 0 {
		t.Fatal("manual proxy trusted an invalid upstream certificate", response.StatusCode, badHits.Load())
	}
	failed := browserProxyCaptured(t, captures)
	if failed.Response.Status != 0 || !failed.Response.BodyTruncated || failed.Request.Path != "/private" {
		t.Fatal("failed upstream TLS lost its request or invented a response", failed)
	}
}
