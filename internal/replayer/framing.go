package replayer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strconv"
	"strings"
	"sync"

	"ffuuzz/internal/model"
)

// framingTransport sends one bounded HTTP/1.1 request on a fresh connection.
// It never pools connections, pipelines another request, or follows redirects.
type framingTransport struct {
	base      *http.Transport
	mode      string
	maxBody   int
	maxTarget uint64
}

func newFramingTransport(base http.RoundTripper, mode string, limits model.HTTPRequestLimits, prefixBytes int) (http.RoundTripper, error) {
	if mode != "conflicting_content_length" && mode != "content_length_transfer_encoding" {
		return nil, fmt.Errorf("unsupported HTTP/1.1 framing mode")
	}
	if base == nil {
		base = http.DefaultTransport
	}
	tr, ok := base.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("HTTP/1.1 framing requires an HTTP transport")
	}
	//nolint:staticcheck // Reject legacy dialers too: raw framing must never bypass custom TLS routing.
	if tr.DialTLS != nil || tr.DialTLSContext != nil || tr.Dial != nil {
		return nil, fmt.Errorf("HTTP/1.1 framing does not support custom legacy/TLS dialers")
	}
	// Generation limits exclude the configured prefix; count it on the wire.
	return &framingTransport{base: tr, mode: mode, maxBody: limits.MaxBodyLen, maxTarget: uint64(limits.MaxURLLen) + uint64(prefixBytes)}, nil
}

func (t *framingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, fmt.Errorf("framing requires http or https")
	}
	if t.base.Proxy != nil {
		proxy, err := t.base.Proxy(req)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			return nil, fmt.Errorf("HTTP/1.1 framing through a proxy is unsupported")
		}
	}
	wire, err := t.requestBytes(req)
	if err != nil {
		return nil, err
	}
	addr := req.URL.Host
	if req.URL.Port() == "" {
		port := "80"
		if req.URL.Scheme == "https" {
			port = "443"
		}
		addr = net.JoinHostPort(req.URL.Hostname(), port)
	}
	trace := httptrace.ContextClientTrace(req.Context())
	if trace != nil && trace.GetConn != nil {
		trace.GetConn(addr)
	}
	dial := t.base.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(req.Context(), "tcp", addr)
	if err != nil {
		return nil, err
	}
	socket := conn
	stop := context.AfterFunc(req.Context(), func() { _ = socket.Close() })
	cleanup := func() { stop(); _ = conn.Close() }
	if req.URL.Scheme == "https" {
		config := &tls.Config{}
		if t.base.TLSClientConfig != nil {
			config = t.base.TLSClientConfig.Clone()
		}
		if config.ServerName == "" {
			config.ServerName = req.URL.Hostname()
		}
		config.NextProtos = []string{"http/1.1"}
		secure := tls.Client(conn, config)
		if err := secure.HandshakeContext(req.Context()); err != nil {
			cleanup()
			return nil, err
		}
		// Keep cancellation attached to the original socket; TLS owns that socket.
		conn = secure
	}
	if trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{Conn: conn})
	}
	_, err = io.Copy(conn, bytes.NewReader(wire))
	if trace != nil && trace.WroteRequest != nil {
		trace.WroteRequest(httptrace.WroteRequestInfo{Err: err})
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	reader := bufio.NewReaderSize(conn, (64<<10)+1)
	var resp *http.Response
	headerBytes := 0
	for {
		// Limit all response header blocks, including informational responses.
		var headers bytes.Buffer
		for {
			line, err := reader.ReadSlice('\n')
			headerBytes += len(line)
			if headerBytes > 64<<10 {
				cleanup()
				return nil, fmt.Errorf("%w: response headers exceed 64 KiB", model.ErrResponseHeadersTooLarge)
			}
			headers.Write(line)
			if err != nil {
				cleanup()
				return nil, err
			}
			if bytes.Equal(line, []byte("\r\n")) {
				break
			}
		}
		responseReader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(headers.Bytes()), reader), (64<<10)+1)
		resp, err = http.ReadResponse(responseReader, req)
		reader = responseReader
		if err != nil {
			cleanup()
			return nil, err
		}
		if resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != 101 {
			_ = resp.Body.Close()
			continue
		}
		if resp.StatusCode == 101 {
			_ = resp.Body.Close()
			cleanup()
			return nil, fmt.Errorf("HTTP upgrade is unsupported for framing probes")
		}
		break
	}
	resp.Request = req
	body := &framingBody{ReadCloser: resp.Body, cleanup: cleanup}
	resp.Body = body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		resp.Body = &framingGzipBody{body: body}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Uncompressed = true
	}
	return resp, nil
}

func (t *framingTransport) requestBytes(req *http.Request) ([]byte, error) {
	if !httpToken(req.Method) || req.Method == "CONNECT" {
		return nil, fmt.Errorf("unsupported framing request method")
	}
	target := req.URL.RequestURI()
	if uint64(len(target)) > t.maxTarget || strings.ContainsAny(target, "\r\n ") {
		return nil, fmt.Errorf("invalid framing request target")
	}
	if strings.ContainsAny(req.Host, "\r\n") {
		return nil, fmt.Errorf("invalid framing host")
	}
	var body []byte
	var err error
	if req.Body != nil {
		body, err = io.ReadAll(io.LimitReader(req.Body, int64(t.maxBody)+1))
	}
	if err != nil {
		return nil, err
	}
	if len(body) > t.maxBody {
		return nil, fmt.Errorf("request body exceeds %d bytes", t.maxBody)
	}
	lengths := req.Header.Values("Content-Length")
	for _, value := range lengths {
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil || n > uint64(t.maxBody)+1 {
			return nil, fmt.Errorf("invalid framing Content-Length")
		}
	}
	if t.mode == "conflicting_content_length" {
		if len(lengths) != 2 || lengths[0] == lengths[1] || len(req.Header.Values("Transfer-Encoding")) != 0 {
			return nil, fmt.Errorf("conflicting framing requires two distinct Content-Length values")
		}
	} else if len(lengths) != 1 || len(req.Header.Values("Transfer-Encoding")) != 1 || req.Header.Get("Transfer-Encoding") != "chunked" {
		return nil, fmt.Errorf("conflicting framing requires Content-Length and chunked Transfer-Encoding")
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "%s %s HTTP/1.1\r\nHost: %s\r\n", req.Method, target, req.Host)
	names := make([]string, 0, len(req.Header))
	for name := range req.Header {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !httpToken(name) {
			return nil, fmt.Errorf("invalid framing header name")
		}
		if strings.EqualFold(name, "Host") || strings.EqualFold(name, "Connection") || strings.EqualFold(name, "Accept-Encoding") {
			continue
		}
		for _, value := range req.Header[name] {
			for _, b := range []byte(value) {
				if b == 127 || b < 32 && b != '\t' {
					return nil, fmt.Errorf("invalid framing header value")
				}
			}
			fmt.Fprintf(&out, "%s: %s\r\n", name, value)
		}
		if out.Len() > 64<<10 {
			return nil, fmt.Errorf("request headers exceed 64 KiB")
		}
	}
	out.WriteString("Connection: close\r\nAccept-Encoding: gzip\r\n\r\n")
	if t.mode == "content_length_transfer_encoding" {
		if len(body) > 0 {
			fmt.Fprintf(&out, "%x\r\n", len(body))
			out.Write(body)
			out.WriteString("\r\n")
		}
		out.WriteString("0\r\n\r\n")
	} else {
		out.Write(body)
	}
	return out.Bytes(), nil
}

func httpToken(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

type framingBody struct {
	io.ReadCloser
	once    sync.Once
	cleanup func()
}

func (b *framingBody) Close() error {
	b.once.Do(b.cleanup)
	return b.ReadCloser.Close()
}

// Initialize gzip during Read so malformed compression is a response-body error.
type framingGzipBody struct {
	body   io.ReadCloser
	reader *gzip.Reader
}

func (b *framingGzipBody) Read(p []byte) (int, error) {
	if b.reader == nil {
		reader, err := gzip.NewReader(b.body)
		if err != nil {
			return 0, err
		}
		b.reader = reader
	}
	return b.reader.Read(p)
}
func (b *framingGzipBody) Close() error {
	if b.reader != nil {
		_ = b.reader.Close()
	}
	return b.body.Close()
}
