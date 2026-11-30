// Package httputil provides shared HTTP helpers used by the proxy and API server.
package httputil

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// ValidMediaType bounds imported MIME metadata before it becomes an HTTP header.
func ValidMediaType(value string) bool {
	if len(value) == 0 || len(value) > 4096 || !httpguts.ValidHeaderFieldValue(value) {
		return false
	}
	_, _, err := mime.ParseMediaType(value)
	return err == nil
}

var hopByHopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Keep-Alive",
	"TE",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

// RemoveHopByHop strips hop-by-hop headers from the given header map.
func RemoveHopByHop(h http.Header) {
	// Connection can nominate additional fields that belong only to this hop.
	for _, value := range h.Values("Connection") {
		for _, field := range strings.Split(value, ",") {
			if field = strings.TrimSpace(field); field != "" {
				h.Del(field)
			}
		}
	}
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
}

// CopyHeaders copies all headers from src to dst.
func CopyHeaders(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// LimitedBuffer is a size-limited byte buffer that tracks whether data was
// truncated.
type LimitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func NewLimitedBuffer(limit int) *LimitedBuffer {
	return &LimitedBuffer{limit: limit}
}

func (b *LimitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) <= remaining {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remaining])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *LimitedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *LimitedBuffer) Truncated() bool {
	return b.truncated
}

// TeeReadCloser mirrors reads to a secondary writer while preserving close semantics.
type TeeReadCloser struct {
	r io.ReadCloser
	w io.Writer
}

// NewTeeReadCloser returns an io.ReadCloser that mirrors reads to w.
// Returns nil if r or w is nil.
func NewTeeReadCloser(r io.ReadCloser, w io.Writer) io.ReadCloser {
	if r == nil || w == nil {
		return r
	}
	return &TeeReadCloser{r: r, w: w}
}

func (t *TeeReadCloser) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		_, _ = t.w.Write(p[:n])
	}
	return n, err
}

func (t *TeeReadCloser) Close() error {
	return t.r.Close()
}
