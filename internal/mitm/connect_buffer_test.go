package mitm

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type bufferedConnectWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
	rw   *bufio.ReadWriter
}

func (w *bufferedConnectWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, w.rw, nil
}

// Send CONNECT and ClientHello together, reading the response while net.Pipe writes.
type optimisticTLSConn struct {
	net.Conn
	reader *bufio.Reader
	prefix string
}

func (c *optimisticTLSConn) Write(b []byte) (int, error) {
	if c.prefix == "" {
		return c.Conn.Write(b)
	}
	prefix := c.prefix
	c.prefix = ""
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := c.Conn.Write(append([]byte(prefix), b...))
		done <- result{n, err}
	}()
	if _, err := http.ReadResponse(c.reader, &http.Request{Method: http.MethodConnect}); err != nil {
		_ = c.Close()
		<-done
		return 0, err
	}
	r := <-done
	return max(0, r.n-len(prefix)), r.err
}

func (c *optimisticTLSConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func TestCONNECTPreservesBufferedTLSAndRawConnectionIdentity(t *testing.T) {
	cs := testCertStore(t, t.TempDir())
	if _, err := cs.GetCertFor("example.test"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		optimistic bool
		bufferSize int
	}{
		{"ordinary", false, 4096}, {"prefetched_hello", true, 4096}, {"partial_hello", true, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(Config{CertStore: cs, Logger: zerolog.Nop()})
			server, client := net.Pipe()
			defer func() { _ = server.Close() }()
			defer func() { _ = client.Close() }()
			_ = client.SetDeadline(time.Now().Add(3 * time.Second))
			finished := make(chan error, 1)
			buffered := make(chan int, 1)
			go func() {
				reader := bufio.NewReaderSize(server, tc.bufferSize)
				req, err := http.ReadRequest(reader)
				if err != nil {
					finished <- err
					return
				}
				buffered <- reader.Buffered()
				p.ServeHTTP(&bufferedConnectWriter{httptest.NewRecorder(), server, bufio.NewReadWriter(reader, bufio.NewWriter(server))}, req)
				finished <- nil
			}()
			prefix := "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n"
			reader := bufio.NewReader(client)
			wire := client
			if tc.optimistic {
				wire = &optimisticTLSConn{Conn: client, reader: reader, prefix: prefix}
			} else {
				if _, err := io.WriteString(client, prefix); err != nil {
					t.Fatal(err)
				}
				if _, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect}); err != nil {
					t.Fatal(err)
				}
			}
			// This local handshake tests buffering, not trust in the temporary test CA.
			conn := tls.Client(wire, &tls.Config{InsecureSkipVerify: true, ServerName: "example.test"})
			if err := conn.Handshake(); err != nil {
				t.Fatal(err)
			}
			if n := <-buffered; (n > 0) != tc.optimistic {
				t.Fatalf("unexpected prefetched bytes: %d", n)
			}
			p.mu.Lock()
			_, rawRegistered := p.hijacked[server]
			p.mu.Unlock()
			if !rawRegistered {
				t.Fatal("shutdown lost the raw connection identity")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := p.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := client.Write([]byte{0}); err != io.ErrClosedPipe {
				t.Fatalf("shutdown did not close the tunnel: %v", err)
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			p.mu.Lock()
			remaining := len(p.hijacked)
			p.mu.Unlock()
			if remaining != 0 {
				t.Fatal("shutdown left a registered connection")
			}
		})
	}
}
