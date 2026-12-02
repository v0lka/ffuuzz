package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"ffuuzz/internal/crawler"
	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/store"
	"github.com/rs/zerolog"
)

type crawlRecorder struct {
	capture func(model.Exchange, *url.URL) error
}

func (r *crawlRecorder) Record(tx *recorder.TxRecord) error {
	u, err := url.Parse(tx.URL)
	if err != nil {
		return err
	}
	ex := recorder.TxRecordToExchange(*tx)
	ex.Request.Path = u.EscapedPath()
	return r.capture(ex, u)
}
func (r *crawlRecorder) Close() error { return nil }

// Each crawl owns a loopback-only proxy, cookie jar, gate and recorder. Ordinary
// proxy traffic cannot bypass or consume a crawl's request budget.
func crawlProxyFactory(cs *store.CertStore, skipVerify bool, logger zerolog.Logger, shared ...func(context.Context) (func(), error)) crawler.ProxyFactory {
	return func(ctx context.Context, cfg model.CrawlConfig, gate func(context.Context, *http.Request) error, capture func(model.Exchange, *url.URL) error) (*crawler.ProxyEndpoint, error) {
		var certificates map[string]tls.Certificate
		var pins []string
		if cfg.Mode == "browser" {
			certificates = make(map[string]tls.Certificate)
			for _, raw := range cfg.ScopeOrigins {
				u, err := url.Parse(raw)
				if err != nil {
					return nil, fmt.Errorf("invalid browser scope origin")
				}
				if u.Scheme != "https" {
					continue
				}
				host := strings.ToLower(u.Hostname())
				if _, exists := certificates[host]; exists {
					continue
				}
				leaf, err := cs.GetCertFor(host)
				if err != nil {
					return nil, fmt.Errorf("prepare browser certificate: %w", err)
				}
				x, err := x509.ParseCertificate(leaf.Certificate[0])
				if err != nil {
					return nil, fmt.Errorf("parse browser certificate: %w", err)
				}
				hash := sha256.Sum256(x.RawSubjectPublicKeyInfo)
				pins = append(pins, base64.StdEncoding.EncodeToString(hash[:]))
				certificates[host] = leaf
			}
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		var mu sync.Mutex
		closed := false
		var certificateForHost func(string) (tls.Certificate, error)
		if certificates != nil {
			// Retaining leaves prevents unrelated proxy traffic or LRU eviction
			// from changing a running browser job's pinned keys.
			certificateForHost = func(host string) (tls.Certificate, error) {
				if leaf, ok := certificates[strings.ToLower(host)]; ok {
					return leaf, nil
				}
				return tls.Certificate{}, fmt.Errorf("host outside browser HTTPS scope")
			}
		}
		var acquire func(context.Context) (func(), error)
		if len(shared) > 0 {
			acquire = shared[0]
		}
		proxy := mitm.New(mitm.Config{AcquireForward: acquire, CertificateForHost: certificateForHost, CertStore: cs, Recorder: &crawlRecorder{capture: capture}, MaxBodyBytes: cfg.MaxBodyBytes, TLSSkipVerify: skipVerify, Logger: logger, Context: ctx, DisableKeepAlives: true, ForwardTimeout: time.Duration(cfg.RequestTimeoutMS) * time.Millisecond,
			ResponseBodyLimit:      func(r *http.Request) int { return crawler.ResponseBodyLimit(cfg, r) },
			RewriteResponseHeaders: crawler.RewriteResponseHeaders,
			BeforeForward: func(callCtx context.Context, r *http.Request) error {
				mu.Lock()
				closing := closed
				mu.Unlock()
				if closing {
					return context.Canceled
				}
				return gate(callCtx, r)
			},
		})
		srv := &http.Server{Handler: proxy, ReadHeaderTimeout: time.Duration(cfg.RequestTimeoutMS) * time.Millisecond, IdleTimeout: time.Duration(cfg.RequestTimeoutMS) * time.Millisecond}
		go func() {
			if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
				logger.Error().Err(err).Msg("crawl proxy exited")
			}
		}()
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(cs.RootCAPEM()) {
			_ = srv.Close()
			return nil, fmt.Errorf("crawl CA unavailable")
		}
		return &crawler.ProxyEndpoint{URL: "http://" + listener.Addr().String(), TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, BrowserSPKI: pins, Close: func(closeCtx context.Context) error {
			mu.Lock()
			closed = true
			mu.Unlock()
			_ = srv.Close()
			// The proxy drains both handlers, including recording, and CONNECT tunnels.
			return proxy.Shutdown(closeCtx)
		}}, nil
	}
}
