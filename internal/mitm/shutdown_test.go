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

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

type blockedRecorder struct {
	entered chan struct{}
	release chan struct{}
}

func (r *blockedRecorder) Record(*recorder.TxRecord) error {
	close(r.entered)
	<-r.release
	return nil
}
func (*blockedRecorder) Close() error { return nil }

func TestShutdownDrainsTLSRecordingAndClosesTunnel(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	r := &blockedRecorder{entered: make(chan struct{}), release: make(chan struct{})}
	cs := testCertStore(t, t.TempDir())
	p := New(Config{CertStore: cs, Recorder: r, Logger: zerolog.Nop(), TLSSkipVerify: true, MaxBodyBytes: 1024})
	server := httptest.NewServer(p)
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	host := target.Listener.Addr().String()
	if _, err := io.WriteString(conn, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "CONNECT"})
	if err != nil || response.StatusCode != 200 {
		t.Fatal(response, err)
	}
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}) // Dedicated test CA; no system trust changes.
	if err := client.Handshake(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, "GET /probe HTTP/1.1\r\nHost: "+host+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not reach recording")
	}
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.Shutdown(short); err != context.DeadlineExceeded {
		t.Fatal("returned before recording completed", err)
	}
	close(r.release)
	ctx, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := p.Shutdown(ctx); err != nil {
		t.Fatal("TLS tunnel or recording leaked", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.hijacked) != 0 {
		t.Fatal("hijacked connection retained")
	}
}

// Silent preconnected sockets must not consume the recording drain deadline.
func TestShutdownClosesConnectionsWithoutAnAcceptedRequest(t *testing.T) {
	p := New(Config{Logger: zerolog.Nop()})
	server := httptest.NewUnstartedServer(p)
	entered := make(chan struct{}, 1)
	server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		p.pending.Track(conn, state)
		if state == http.StateNew {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
	}
	p.server = server.Config
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("TCP connection was not accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if err := p.Shutdown(ctx); err != nil {
		t.Fatal("silent socket delayed shutdown", err)
	}
	// A late accept is rejected under the same admission rule.
	late, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	p.pending.Track(late, http.StateNew)
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("late connection was not closed", err)
	}
}
