package mitm

import (
	"bytes"
	"errors"
	"io"
	"sync"

	"ffuuzz/internal/httputil"
)

// The transport can finish a response while its request writer is still reading.
type requestCapture struct {
	body     io.ReadCloser
	mu       sync.Mutex
	buffer   *httputil.LimitedBuffer
	expected int64
	read     int64
	eof      bool
	failed   bool
	sealed   bool
}

func newRequestCapture(body io.ReadCloser, expected int64, limit int) *requestCapture {
	// A nonempty Body with zero ContentLength is unknown to http.Transport.
	if expected == 0 {
		expected = -1
	}
	return &requestCapture{body: body, buffer: httputil.NewLimitedBuffer(limit), expected: expected}
}

func (c *requestCapture) Read(p []byte) (int, error) {
	// Never hold the capture lock across a potentially blocked network read.
	n, err := c.body.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.sealed {
		c.read += int64(n)
		if n > 0 {
			_, _ = c.buffer.Write(p[:n])
		}
		c.eof = c.eof || errors.Is(err, io.EOF)
		c.failed = c.failed || err != nil && !errors.Is(err, io.EOF)
	}
	return n, err
}

func (c *requestCapture) Close() error { return c.body.Close() }

// Sealing returns owned bytes immediately; later transport reads cannot mutate them.
func (c *requestCapture) seal() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sealed = true
	complete := c.eof
	if c.expected >= 0 {
		complete = c.read == c.expected
	}
	return bytes.Clone(c.buffer.Bytes()), c.buffer.Truncated() || c.failed || !complete
}
