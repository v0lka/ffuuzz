// Package mitm implements the MITM proxy that intercepts and records HTTPS traffic.
package mitm

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/config"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/metrics"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/store"
)

// Config holds the MITM proxy configuration.
type Config struct {
	AuthToken      string
	AcquireForward func(context.Context) (func(), error)
	ListenAddr     string
	CertStore      *store.CertStore
	Recorder       recorder.Recorder
	MaxBodyBytes   int
	TLSSkipVerify  bool
	Logger         zerolog.Logger
	// Permission checks do not change forwarding or capture behavior.
	AuthorizeRequest func(context.Context, *http.Request) error
	AuthorizeConnect func(context.Context, string) error
	DialContext      func(context.Context, string, string) (net.Conn, error)
	// Per-job hooks are optional; the ordinary recording proxy keeps its behavior.
	BeforeForward     func(context.Context, *http.Request) error
	Context           context.Context
	DisableKeepAlives bool
	ForwardTimeout    time.Duration
	// A positive override replaces the 30-second active client I/O bound.
	ClientIOTimeout time.Duration
	// CertificateForHost lets a browser crawl retain the exact pinned leaf keys.
	CertificateForHost func(string) (tls.Certificate, error)
	// ResponseBodyLimit selects a bounded per-request capture/forwarding budget.
	ResponseBodyLimit func(*http.Request) int
	// RewriteResponseHeaders changes the client response while preserving captured evidence.
	RewriteResponseHeaders func(*http.Request, http.Header)
	// Native RPC handlers receive the fixed CONNECT target from the composition root.
	GRPCHandler func(string) http.Handler
}

// Proxy is the MITM HTTP/HTTPS proxy that intercepts traffic for recording.
type Proxy struct {
	cfg       Config
	transport *http.Transport
	server    *http.Server
	logger    zerolog.Logger
	mu        sync.Mutex
	closing   bool
	hijacked  map[net.Conn]struct{}
	pending   httputil.PendingConnections
	slots     chan struct{}
	tunnelWG  sync.WaitGroup
	requestWG sync.WaitGroup
	rpcSlots  chan struct{}
	cancel    context.CancelFunc
}

// New creates a MITM Proxy with the given configuration.
func New(cfg Config) *Proxy {
	parent := cfg.Context
	if parent == nil {
		parent = context.Background()
	}
	proxyCtx, cancel := context.WithCancel(parent)
	cfg.Context = proxyCtx
	tr := &http.Transport{
		Proxy:               nil,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 10,
		DisableKeepAlives:   cfg.DisableKeepAlives,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: cfg.TLSSkipVerify,
		},
	}
	if cfg.DialContext != nil {
		tr.DialContext = cfg.DialContext
	}
	return &Proxy{cfg: cfg, transport: tr, logger: cfg.Logger, cancel: cancel, hijacked: make(map[net.Conn]struct{}), slots: make(chan struct{}, 64), rpcSlots: make(chan struct{}, 16)}
}

func (p *Proxy) clientIOTimeout() time.Duration {
	if p.cfg.ClientIOTimeout > 0 {
		return p.cfg.ClientIOTimeout
	}
	return 30 * time.Second
}

// ListenAndServe starts the proxy and returns the underlying *http.Server
// so the caller can call Shutdown for graceful stop.
func (p *Proxy) ListenAndServe() (*http.Server, error) {
	if err := config.ValidateProxyAccess(p.cfg.ListenAddr, p.cfg.AuthToken); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return nil, http.ErrServerClosed
	}
	// Keep listener timeouts and unclaimed connection ownership together.
	p.server = &http.Server{
		Addr:              p.cfg.ListenAddr,
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       p.clientIOTimeout(),
		WriteTimeout:      p.clientIOTimeout(),
		IdleTimeout:       120 * time.Second,
		ConnState:         p.pending.Track,
	}
	srv := p.server
	p.mu.Unlock()
	return srv, srv.ListenAndServe()
}

// Shutdown gracefully shuts down the proxy server. It is safe to call even
// if the server was never started.
func (p *Proxy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closing = true
	if p.cancel != nil {
		p.cancel()
	}
	srv := p.server
	// No accepted request owns preconnected sockets.
	p.pending.StopAdmission()
	for conn := range p.hijacked {
		_ = conn.Close()
	}
	p.mu.Unlock()
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	var serverErr error
	if srv != nil {
		serverErr = srv.Shutdown(ctx)
	}
	done := make(chan struct{})
	go func() { p.tunnelWG.Wait(); p.requestWG.Wait(); close(done) }()
	select {
	case <-done:
		return serverErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect && (r.URL.Host == "" || (r.URL.Scheme != "http" && r.URL.Scheme != "https")) {
		http.Error(w, "absolute HTTP(S) proxy URL required", 400)
		return
	}
	if !p.authorized(w, r) {
		return
	}
	if p.slots != nil {
		select {
		case p.slots <- struct{}{}:
			defer func() { <-p.slots }()
		default:
			http.Error(w, "proxy concurrency limit reached", http.StatusServiceUnavailable)
			return
		}
	}
	if r.Method == http.MethodConnect {
		p.handleCONNECT(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		http.Error(w, "proxy is stopping", http.StatusServiceUnavailable)
		return
	}
	p.requestWG.Add(1)
	p.mu.Unlock()
	defer p.requestWG.Done()
	start := time.Now()
	reqID := httputil.NewRequestID()

	outReq := r.Clone(r.Context())
	if p.cfg.Context != nil {
		ctx, cancel := context.WithCancel(outReq.Context())
		stop := context.AfterFunc(p.cfg.Context, cancel)
		defer stop()
		defer cancel()
		outReq = outReq.WithContext(ctx)
	}
	outReq.RequestURI = ""
	// Proxy credentials also stay private inside an authenticated CONNECT tunnel.
	outReq.Header.Del("Proxy-Authorization")

	if outReq.URL.Scheme == "" {
		outReq.URL.Scheme = "http"
	}
	if outReq.URL.Host == "" {
		outReq.URL.Host = outReq.Host
	}

	if p.cfg.AuthorizeRequest != nil {
		if err := p.cfg.AuthorizeRequest(outReq.Context(), outReq); err != nil {
			http.Error(w, "manual capture request blocked", http.StatusForbidden)
			return
		}
	}
	httputil.RemoveHopByHop(outReq.Header)
	if p.cfg.BeforeForward != nil {
		if err := p.cfg.BeforeForward(outReq.Context(), outReq); err != nil {
			w.Header().Set("X-FFUUZZ-Crawl-Blocked", "1")
			http.Error(w, "crawl request blocked", http.StatusForbidden)
			return
		}
		// A crawl's RPS queue is outside the actual HTTP request budget.
		start = time.Now()
	}
	if p.cfg.AcquireForward != nil {
		release, err := p.cfg.AcquireForward(outReq.Context())
		if err != nil {
			http.Error(w, "traffic budget unavailable", http.StatusServiceUnavailable)
			return
		}
		defer release()
		start = time.Now()
	}
	if p.cfg.ForwardTimeout > 0 {
		ctx, cancel := context.WithTimeout(outReq.Context(), p.cfg.ForwardTimeout)
		defer cancel()
		outReq = outReq.WithContext(ctx)
	}

	var requestBody *requestCapture
	if r.Body != nil && r.Body != http.NoBody {
		requestBody = newRequestCapture(r.Body, r.ContentLength, p.cfg.MaxBodyBytes)
		outReq.Body = requestBody
	}

	// Every forwarded attempt retains its request, including an absent upstream response.
	tx := &recorder.TxRecord{RequestID: reqID, Time: start, Method: r.Method,
		URL: outReq.URL.String(), ReqHeaders: outReq.Header.Clone(), RespTrunc: true}
	defer func() {
		elapsed := time.Since(start)
		metrics.RequestDuration.Observe(elapsed.Seconds())
		tx.Timings = map[string]int64{"total_ms": elapsed.Milliseconds()}
		if requestBody != nil {
			body, incomplete := requestBody.seal()
			tx.ReqTrunc = incomplete
			if len(body) > 0 {
				tx.ReqBody = recorder.EncodeBodyToBase64(body)
			}
		}
		if p.cfg.Recorder != nil {
			if err := p.cfg.Recorder.Record(tx); err != nil {
				p.logger.Error().Err(logging.ErrorForLog(err)).Str("request_id", reqID).Msg("recorder error")
			}
		}
	}()

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		p.logger.Error().Err(logging.ErrorForLog(err)).Str("request_id", reqID).Str("url", logging.URLForLog(outReq.URL.String())).Msg("upstream error")
		if p.cfg.BeforeForward != nil {
			w.Header().Set("X-FFUUZZ-Crawl-Upstream-Error", "1")
		}
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	httputil.RemoveHopByHop(resp.Header)
	httputil.CopyHeaders(w.Header(), resp.Header)
	if p.cfg.RewriteResponseHeaders != nil {
		p.cfg.RewriteResponseHeaders(outReq, w.Header())
	}
	if p.cfg.BeforeForward != nil {
		// Reserve crawl control headers for proxy errors and retain the upstream headers for recording.
		w.Header().Del("X-FFUUZZ-Crawl-Blocked")
		w.Header().Del("X-FFUUZZ-Crawl-Upstream-Error")
		// Crawl clients read EOF only after synchronous recording has completed.
		w.Header().Del("Content-Length")
	}
	w.Header().Set("X-Request-ID", reqID)
	w.WriteHeader(resp.StatusCode)

	responseLimit := p.cfg.MaxBodyBytes
	if p.cfg.ResponseBodyLimit != nil {
		responseLimit = p.cfg.ResponseBodyLimit(outReq)
	}
	respBuf := httputil.NewLimitedBuffer(responseLimit)
	var clientWriter io.Writer = w
	if p.cfg.BeforeForward == nil && (resp.ContentLength < 0 || strings.EqualFold(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]), "text/event-stream")) {
		// Unknown-length streams and SSE must deliver each chunk as it arrives.
		clientWriter = flushingResponseWriter{w}
	}
	mw := io.MultiWriter(clientWriter, respBuf)

	responseReader := io.Reader(resp.Body)
	if p.cfg.BeforeForward != nil {
		responseReader = io.LimitReader(resp.Body, int64(responseLimit)+1)
	}
	_, copyErr := io.Copy(mw, responseReader)
	if copyErr != nil {
		p.logger.Error().Err(logging.ErrorForLog(copyErr)).Str("request_id", reqID).Msg("error copying response body")
	}
	if p.cfg.BeforeForward == nil {
		// Flush known-length small responses before waiting for bounded capture storage.
		_ = http.NewResponseController(w).Flush()
	}

	// Recorded metadata follows the stored representation; wire headers stay intact.
	recordedHeaders, recordedBody, incomplete, decodeErr := recordedResponse(resp.Header, respBuf.Bytes(), respBuf.Truncated() || copyErr != nil, responseLimit)
	if decodeErr != nil {
		p.logger.Warn().Err(decodeErr).Str("request_id", reqID).Msg("gzip decompress failed; storing raw response body")
	}
	tx.RespStatus, tx.RespHeaders, tx.RespTrunc = resp.StatusCode, recordedHeaders, incomplete
	if len(recordedBody) > 0 {
		tx.RespBody = recorder.EncodeBodyToBase64(recordedBody)
	}
	if copyErr != nil && p.cfg.BeforeForward == nil {
		// Abort incomplete streams after retaining their partial capture, without a success terminator.
		panic(http.ErrAbortHandler)
	}
}

type singleConnListener struct {
	conn   net.Conn
	once   sync.Once
	connCh chan net.Conn
	done   chan struct{}
}

func newSingleConnListener(c net.Conn) *singleConnListener {
	ch := make(chan net.Conn, 1)
	ch <- c
	return &singleConnListener{
		conn:   c,
		connCh: ch,
		done:   make(chan struct{}),
	}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connCh:
		return c, nil
	case <-l.done:
		return nil, io.EOF
	}
}

func (l *singleConnListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *singleConnListener) Addr() net.Addr {
	return l.conn.LocalAddr()
}

func (p *Proxy) handleCONNECT(w http.ResponseWriter, r *http.Request) {
	if p.cfg.AuthorizeConnect != nil {
		if err := p.cfg.AuthorizeConnect(r.Context(), r.Host); err != nil {
			http.Error(w, "manual capture request blocked", http.StatusForbidden)
			return
		}
	}
	reqID := httputil.NewRequestID()
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		metrics.ConnectErrors.WithLabelValues("hijack_unsupported").Inc()
		p.logger.Error().Str("request_id", reqID).Str("host", r.Host).Msg("hijack not supported")
		http.Error(w, "hijack not supported", http.StatusInternalServerError)
		return
	}

	clientConn, buffered, err := hj.Hijack()
	if err != nil {
		metrics.ConnectErrors.WithLabelValues("hijack_failed").Inc()
		p.logger.Error().Err(err).Str("request_id", reqID).Str("host", r.Host).Msg("hijack failed")
		http.Error(w, "hijack failed", http.StatusInternalServerError)
		return
	}

	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		_ = clientConn.Close()
		return
	}
	p.hijacked[clientConn] = struct{}{}
	p.tunnelWG.Add(1)
	p.mu.Unlock()
	defer p.tunnelWG.Done()
	defer func() { p.mu.Lock(); delete(p.hijacked, clientConn); p.mu.Unlock() }()
	authority := r.Host
	if _, _, splitErr := net.SplitHostPort(authority); splitErr != nil {
		authority = net.JoinHostPort(host, "443")
	}
	// Keep the raw connection registered; TLS must also consume prefetched bytes.
	p.mitmHTTPS(&bufferedConn{Conn: clientConn, reader: buffered.Reader}, host, reqID, authority)
}

// Hijack may leave the start of ClientHello in the HTTP server's reader.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func (p *Proxy) mitmHTTPS(clientConn net.Conn, host string, connectReqID string, authorities ...string) {
	defer func() { _ = clientConn.Close() }()
	if p.cfg.Context != nil {
		stop := context.AfterFunc(p.cfg.Context, func() { _ = clientConn.Close() })
		defer stop()
	}

	_, err := clientConn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	if err != nil {
		metrics.ConnectErrors.WithLabelValues("write_200").Inc()
		p.logger.Error().Err(err).Str("request_id", connectReqID).Str("host", host).Msg("failed to write 200 to client")
		return
	}

	getCertificate := p.cfg.CertStore.GetCertFor
	if p.cfg.CertificateForHost != nil {
		getCertificate = p.cfg.CertificateForHost
	}
	leaf, err := getCertificate(host)
	if err != nil {
		metrics.ConnectErrors.WithLabelValues("cert_generation").Inc()
		p.logger.Error().Err(err).Str("request_id", connectReqID).Str("host", host).Msg("GetCertFor failed")
		return
	}

	// Apply TLS handshake timeout
	if deadline := p.cfg.CertStore.HandshakeTimeout(); deadline > 0 {
		_ = clientConn.SetDeadline(time.Now().Add(deadline))
	}

	tlsCfg := p.cfg.CertStore.TLSConfigForClient(leaf)
	if p.cfg.GRPCHandler != nil {
		tlsCfg.NextProtos = []string{"h2", "http/1.1"}
	}
	tlsConn := tls.Server(clientConn, tlsCfg)

	if err := tlsConn.Handshake(); err != nil {
		metrics.ConnectErrors.WithLabelValues("tls_handshake").Inc()
		p.logger.Warn().Err(err).Str("request_id", connectReqID).Str("host", host).Msg("TLS handshake failed")
		return
	}

	// Reset deadline after successful handshake
	if err := tlsConn.SetDeadline(time.Time{}); err != nil {
		p.logger.Debug().Err(err).Str("host", host).Msg("reset deadline failed")
	}
	// HTTP/2 RPC streams share the tunnel lifetime and a process-wide admission cap.
	var native http.Handler
	authority := net.JoinHostPort(host, "443")
	if tlsConn.ConnectionState().NegotiatedProtocol == "h2" && p.cfg.GRPCHandler != nil {
		if len(authorities) > 0 {
			authority = authorities[0]
		}
		native = p.cfg.GRPCHandler("https://" + authority)
	}

	ln := newSingleConnListener(tlsConn)
	srv := &http.Server{
		TLSConfig:   tlsCfg,
		HTTP2:       &http.HTTP2Config{MaxConcurrentStreams: 16, MaxReadFrameSize: 1 << 20, MaxReceiveBufferPerConnection: 1 << 20, MaxReceiveBufferPerStream: 1 << 20, SendPingTimeout: 30 * time.Second, PingTimeout: 5 * time.Second},
		BaseContext: func(net.Listener) context.Context { return p.cfg.Context },
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				_ = ln.Close()
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if native != nil {
				if r.Method == http.MethodPost && strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/grpc") && !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/grpc-web") {
					// Shutdown must drain evidence writes after canceling the tunnel.
					p.mu.Lock()
					if p.closing {
						p.mu.Unlock()
						http.Error(w, "proxy is stopping", http.StatusServiceUnavailable)
						return
					}
					p.requestWG.Add(1)
					p.mu.Unlock()
					defer p.requestWG.Done()
					select {
					case p.rpcSlots <- struct{}{}:
						defer func() { <-p.rpcSlots }()
						native.ServeHTTP(w, r)
					default:
						http.Error(w, "RPC concurrency limit reached", http.StatusServiceUnavailable)
					}
					return
				}
				r.URL.Scheme = "https"
				r.URL.Host = authority
				r.Host = authority
			}
			if r.URL.Scheme == "" {
				r.URL.Scheme = "https"
			}
			if r.URL.Host == "" {
				r.URL.Host = r.Host
				if r.URL.Host == "" {
					r.URL.Host = host
				}
			}
			p.handleHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       p.clientIOTimeout(),
		WriteTimeout:      p.clientIOTimeout(),
		IdleTimeout:       120 * time.Second,
	}
	if native != nil {
		srv.MaxHeaderBytes = 32 << 10
	}

	stopServer := context.AfterFunc(p.cfg.Context, func() { _ = srv.Close() })
	defer stopServer()
	defer func() { _ = srv.Close() }()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		p.logger.Debug().Err(err).Str("request_id", connectReqID).Str("host", host).Msg("mitm serve ended")
	}
}
