package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/crawler"
	"ffuuzz/internal/model"
	"ffuuzz/internal/store"
	"github.com/rs/zerolog"
)

func TestCrawlCookieJarRejectsPublicSuffixCookies(t *testing.T) {
	for _, tc := range []struct{ host, suffix string }{
		{"shop.co.uk", "co.uk"},
		{"alice.github.io", "github.io"},
		{"example.com", "com"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			visited := make(chan error, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login" {
					http.SetCookie(w, &http.Cookie{Name: "bad", Value: "injected", Domain: tc.suffix, Path: "/"})
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "ok", Domain: tc.host, Path: "/"})
					http.SetCookie(w, &http.Cookie{Name: "hostonly", Value: "ok", Path: "/"})
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var check error
				if _, err := r.Cookie("bad"); err == nil {
					check = fmt.Errorf("accepted public-suffix cookie: %s", tc.suffix)
				}
				for _, name := range []string{"session", "hostonly"} {
					if cookie, err := r.Cookie(name); err != nil || cookie.Value != "ok" {
						check = fmt.Errorf("lost valid %s cookie", name)
					}
				}
				visited <- check
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, "ok")
			}))
			defer proxy.Close()
			factory := func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*crawler.ProxyEndpoint, error) {
				return &crawler.ProxyEndpoint{URL: proxy.URL, Close: func(context.Context) error { return nil }}, nil
			}
			jobs := &memoryCrawlJobs{jobs: make(map[string]model.CrawlJob)}
			recordings := &memoryCrawlRecordings{sessions: make(map[string]model.RecordingSession)}
			svc := crawler.New(jobs, recordings, factory, "", zerolog.Nop())
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := svc.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			robots, depth := false, 0
			target := "http://" + tc.host
			job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target + "/", RespectRobots: &robots, MaxDepth: &depth,
				Login: []model.CrawlLoginStep{{URL: target + "/login", Method: http.MethodPost, ExpectStatus: http.StatusNoContent}}})
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			if job.Status != model.CrawlFinished || job.Stats.Errors != 0 || job.Stats.Visited != 1 {
				t.Fatalf("crawl failed: %+v", job)
			}
			select {
			case err := <-visited:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("target was not visited")
			}
		})
	}
}

func TestBrowserProxyHoldsScopedLeafPinsAfterCacheEviction(t *testing.T) {
	cs, err := store.NewCertStore(config.CertCacheConfig{MemoryOnly: true, MaxEntries: 1}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := crawler.Normalize(model.CrawlConfig{TargetURL: "https://alpha.test", Mode: "browser",
		ScopeOrigins: []string{"https://beta.test", "https://alpha.test:8443", "http://plain.test"}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := crawlProxyFactory(cs, false, zerolog.Nop())(context.Background(), cfg,
		func(context.Context, *http.Request) error { return nil },
		func(model.Exchange, *url.URL) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := endpoint.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if len(endpoint.BrowserSPKI) != 2 {
		t.Fatalf("expected one leaf pin per HTTPS host: %v", endpoint.BrowserSPKI)
	}
	// Public root keys must not become broad certificate-error exceptions.
	block, _ := pem.Decode(cs.RootCAPEM())
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(endpoint.BrowserSPKI, certificatePin(root)) {
		t.Fatal("browser pinned the public root instead of scoped leaf keys")
	}
	if _, err := cs.GetCertFor("evict.test"); err != nil {
		t.Fatal(err)
	}
	proxyURL, _ := url.Parse(endpoint.URL)
	for _, host := range []string{"alpha.test", "beta.test", "outside.test"} {
		conn, err := net.DialTimeout("tcp", proxyURL.Host, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT status: %d", resp.StatusCode)
		}
		tlsConfig := endpoint.TLSConfig.Clone()
		tlsConfig.ServerName = host
		secure := tls.Client(conn, tlsConfig)
		handshakeErr := secure.Handshake()
		if host == "outside.test" {
			if handshakeErr == nil {
				t.Error("browser proxy accepted an unscoped HTTPS host")
			}
		} else {
			if handshakeErr != nil {
				t.Fatal(handshakeErr)
			}
			pin := certificatePin(secure.ConnectionState().PeerCertificates[0])
			if !slices.Contains(endpoint.BrowserSPKI, pin) {
				t.Errorf("browser proxy changed a pinned key after eviction: %s", host)
			}
		}
		if err := conn.Close(); err != nil && !strings.Contains(err.Error(), "closed") {
			t.Error(err)
		}
	}
}

func certificatePin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}
