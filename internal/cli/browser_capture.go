package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/store"
	"github.com/rs/zerolog"
)

const manualBrowserDuration = time.Hour
const manualBrowserCaptureBytes = 64 << 10

type browserCaptureRecorder struct {
	capture func(model.Exchange, *url.URL) error
}

func (r browserCaptureRecorder) Record(tx *recorder.TxRecord) error {
	u, err := url.Parse(tx.URL)
	if err != nil {
		return err
	}
	return r.capture(recorder.TxRecordToExchange(*tx), u)
}
func (browserCaptureRecorder) Close() error { return nil }

// Browser processes receive only this session's listener and retained leaf keys.
func browserCaptureProxyFactory(cs *store.CertStore, logger zerolog.Logger, acquire func(context.Context) (func(), error), protectedPorts []int, reserve func(context.Context, string, int) (bool, error)) browsercapture.ProxyFactory {
	return browserCaptureProxyFactoryWithListener(cs, logger, acquire, protectedPorts, reserve, net.Listen)
}

func browserCaptureProxyFactoryWithListener(cs *store.CertStore, logger zerolog.Logger, acquire func(context.Context) (func(), error), protectedPorts []int, reserve func(context.Context, string, int) (bool, error), listen func(string, string) (net.Listener, error)) browsercapture.ProxyFactory {
	return func(ctx context.Context, cfg model.BrowserCaptureConfig, gate func(context.Context, *http.Request) error, capture func(model.Exchange, *url.URL) error) (*browsercapture.Endpoint, error) {
		certificates := map[string]tls.Certificate{}
		pins := []string{}
		for _, raw := range cfg.AllowedOrigins {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			u, err := url.Parse(raw)
			if err != nil {
				return nil, err
			}
			if u.Scheme != "https" {
				continue
			}
			host := strings.ToLower(u.Hostname())
			if _, ok := certificates[host]; ok {
				continue
			}
			leaf, err := cs.GetCertFor(host)
			if err != nil {
				return nil, err
			}
			certificate, err := x509.ParseCertificate(leaf.Certificate[0])
			if err != nil {
				return nil, err
			}
			digest := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
			pins = append(pins, base64.StdEncoding.EncodeToString(digest[:]))
			certificates[host] = leaf
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		listener, err := listenBrowserCapture(ctx, cfg.ID, reserve, listen)
		if err != nil {
			return nil, err
		}
		ports := make(map[string]bool)
		for _, port := range protectedPorts {
			if port > 0 {
				ports[strconv.Itoa(port)] = true
			}
		}
		ports[strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)] = true
		local := map[netip.Addr]bool{}
		addresses, err := net.InterfaceAddrs()
		if err != nil {
			_ = listener.Close()
			return nil, err
		}
		for _, address := range addresses {
			if prefix, err := netip.ParsePrefix(address.String()); err == nil {
				local[prefix.Addr().Unmap()] = true
			}
		}
		// Control sees resolved socket addresses, including DNS aliases of loopback.
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			ip = ip.Unmap()
			if ports[port] && err == nil && (ip.IsLoopback() || ip.IsUnspecified() || local[ip]) {
				return errors.New("manual capture control address denied")
			}
			return nil
		}}
		proxyCtx, cancelProxy := context.WithCancel(context.Background())
		proxy := mitm.New(mitm.Config{CertStore: cs, Recorder: browserCaptureRecorder{capture}, Logger: logger, Context: proxyCtx,
			MaxBodyBytes: manualBrowserCaptureBytes, AcquireForward: acquire, ForwardTimeout: manualBrowserDuration, ClientIOTimeout: manualBrowserDuration,
			// Upstream verification remains enabled independently of ordinary replay settings.
			TLSSkipVerify: false, DialContext: dialer.DialContext, AuthorizeRequest: gate,
			AuthorizeConnect: func(call context.Context, authority string) error {
				u, err := url.Parse("https://" + authority)
				if err != nil {
					return err
				}
				return gate(call, &http.Request{Method: http.MethodConnect, URL: u, Host: authority, Header: make(http.Header)})
			},
			CertificateForHost: func(host string) (tls.Certificate, error) {
				if certificate, ok := certificates[strings.ToLower(host)]; ok {
					return certificate, nil
				}
				return tls.Certificate{}, errors.New("manual capture host denied")
			},
		})
		var pending httputil.PendingConnections
		srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: manualBrowserDuration, WriteTimeout: manualBrowserDuration, IdleTimeout: 120 * time.Second, ConnState: pending.Track}
		served := make(chan struct{})
		var stopping atomic.Bool
		var serveErr error // Published by closing served, independently of handler drain.
		endpointErr := func() error {
			select {
			case <-served:
				return serveErr
			default:
				return nil
			}
		}
		go func() {
			defer close(served)
			err := srv.Serve(listener)
			// Only the owner's deliberate socket close is normal; retain other failures.
			if err != nil && !errors.Is(err, http.ErrServerClosed) && (!stopping.Load() || !errors.Is(err, net.ErrClosed)) {
				serveErr = &browsercapture.Error{Code: "PROXY_FAILED"}
				logger.Error().Msg("manual capture listener stopped unexpectedly")
			}
		}()
		var once sync.Once
		done := make(chan struct{})
		var closeErr error
		return &browsercapture.Endpoint{URL: "http://" + listener.Addr().String(), SPKI: pins, Done: served, Err: endpointErr, Close: func(observer context.Context) error {
			once.Do(func() {
				go func() {
					defer close(done)
					stopping.Store(true)
					pending.StopAdmission()
					// A timeout bounds observation, while the owner still joins every producer.
					cancelProxy()
					// Server owns listener closure, including Close before Serve registers it.
					closeErr = srv.Close()
					closeErr = errors.Join(closeErr, proxy.Shutdown(context.Background()))
					<-served
					closeErr = errors.Join(closeErr, endpointErr())
				}()
			})
			select {
			case <-done:
				return closeErr
			case <-observer.Done():
				return observer.Err()
			}
		}}, nil
	}
}

func protectedBrowserPorts(addresses ...string) []int {
	var ports []int
	for _, address := range addresses {
		_, port, err := net.SplitHostPort(address)
		if err == nil {
			n, _ := strconv.Atoi(port)
			if n > 0 {
				ports = append(ports, n)
			}
		}
	}
	return ports
}

// Never serve a reused endpoint until its durable session claim is acknowledged.
func listenBrowserCapture(ctx context.Context, id string, reserve func(context.Context, string, int) (bool, error), listen func(string, string) (net.Listener, error)) (net.Listener, error) {
	if reserve == nil || listen == nil {
		return nil, errors.New("manual proxy port ownership is unavailable")
	}
	for range 64 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		listener, err := listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		address, ok := listener.Addr().(*net.TCPAddr)
		if !ok {
			_ = listener.Close()
			return nil, errors.New("manual proxy requires a TCP socket")
		}
		admitted, err := reserve(ctx, id, address.Port)
		if err != nil {
			_ = listener.Close()
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = listener.Close()
			return nil, err
		}
		if admitted {
			return listener, nil
		}
		_ = listener.Close()
	}
	return nil, errors.New("manual proxy could not reserve a safe port")
}
