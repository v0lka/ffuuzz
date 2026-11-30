package pq

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func ffuuzzConnectFixture(t *testing.T, mode SSLMode) (*Connector, net.Conn) {
	t.Helper()
	missingCert := filepath.Join(t.TempDir(), "missing.crt")
	connector, err := NewConnectorConfig(Config{Host: "127.0.0.1", Port: 5432, User: "fixture",
		Password: "fixture", Database: "fixture", SSLMode: mode, SSLCert: missingCert, SSLRootCert: missingCert})
	if err != nil {
		t.Fatal(err)
	}
	client, peer := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = peer.Close() })
	_ = peer.SetDeadline(time.Now().Add(3 * time.Second))
	connector.Dialer(ffuuzzCancelDialer{func(context.Context) (net.Conn, error) { return client, nil }})
	return connector, peer
}

func ffuuzzStartupPacket(t *testing.T, peer net.Conn) {
	t.Helper()
	var size [4]byte
	if _, err := io.ReadFull(peer, size[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, peer, int64(binary.BigEndian.Uint32(size[:]))-4); err != nil {
		t.Fatal(err)
	}
}

func TestFFUUZZConnectCancelsRawSocketThroughStartup(t *testing.T) {
	for _, stage := range []struct {
		name string
		mode SSLMode
		wait func(*testing.T, net.Conn)
	}{
		{"SSL response", SSLModeRequire, nil},
		{"TLS handshake", SSLModeRequire, func(t *testing.T, peer net.Conn) {
			if _, err := peer.Write([]byte{'S'}); err != nil {
				t.Fatal(err)
			}
			var header [5]byte
			if _, err := io.ReadFull(peer, header[:]); err != nil || header[0] != 22 {
				t.Fatalf("expected TLS ClientHello, got %v: %v", header, err)
			}
			if _, err := io.CopyN(io.Discard, peer, int64(binary.BigEndian.Uint16(header[3:]))); err != nil {
				t.Fatal(err)
			}
		}},
		{"startup", SSLModeDisable, nil},
		{"authentication", SSLModeDisable, func(t *testing.T, peer net.Conn) {
			if _, err := peer.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 3}); err != nil {
				t.Fatal(err)
			}
			if kind, _, err := ffuuzzReadMessage(peer); err != nil || kind != 'p' {
				t.Fatalf("expected PasswordMessage, got %q: %v", kind, err)
			}
		}},
	} {
		t.Run(stage.name, func(t *testing.T) {
			connector, peer := ffuuzzConnectFixture(t, stage.mode)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { _, err := connector.Connect(ctx); result <- err }()
			ffuuzzStartupPacket(t, peer)
			if stage.wait != nil {
				stage.wait(t, peer)
			}
			cancel()
			if err := ffuuzzError(t, result); !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context cancellation, got %v", err)
			}
			if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("socket remained open: %v", err)
			}
		})
	}
}

func TestFFUUZZConnectTimeoutIncludesTargetSessionCheck(t *testing.T) {
	connector, peer := ffuuzzConnectFixture(t, SSLModeDisable)
	connector.cfg.TargetSessionAttrs = TargetSessionAttrsReadOnly
	connector.cfg.ConnectTimeout = time.Second
	result := make(chan error, 1)
	go func() { _, err := connector.Connect(context.Background()); result <- err }()
	ffuuzzStartupPacket(t, peer)
	if _, err := peer.Write([]byte{'Z', 0, 0, 0, 5, 'I'}); err != nil {
		t.Fatal(err)
	}
	if kind, query, err := ffuuzzReadMessage(peer); err != nil || kind != 'Q' || query != "show transaction_read_only" {
		t.Fatalf("expected target-session check, got %q %q: %v", kind, query, err)
	}
	if err := ffuuzzError(t, result); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected connect_timeout, got %v", err)
	}
}

func TestFFUUZZConnectRejectsIncompleteTargetSessionCheck(t *testing.T) {
	connector, peer := ffuuzzConnectFixture(t, SSLModeDisable)
	connector.cfg.TargetSessionAttrs = TargetSessionAttrsStandby
	result := make(chan error, 1)
	go func() { _, err := connector.Connect(context.Background()); result <- err }()
	ffuuzzStartupPacket(t, peer)
	if err := ffuuzzSendFrame(peer, 'Z', 'I'); err != nil {
		t.Fatal(err)
	}
	if kind, query, err := ffuuzzReadMessage(peer); err != nil || kind != 'Q' || query != "select pg_catalog.pg_is_in_recovery()" {
		t.Fatalf("expected standby probe, got %q %q: %v", kind, query, err)
	}
	// Return a positive result row and then drop the connection before ReadyForQuery.
	if err := ffuuzzSendFrame(peer, 'T', 0, 1, 'v', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 16, 0, 1, 255, 255, 255, 255, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := ffuuzzSendFrame(peer, 'D', 0, 1, 0, 0, 0, 1, 't'); err != nil {
		t.Fatal(err)
	}
	_ = peer.Close()
	if err := ffuuzzError(t, result); !errors.Is(err, io.EOF) {
		t.Fatalf("expected lost response to reject connection, got %v", err)
	}
}

func TestFFUUZZConnectClosesSocketBeforeSSLFallback(t *testing.T) {
	for _, mode := range []SSLMode{SSLModePrefer, SSLModeAllow} {
		t.Run(string(mode), func(t *testing.T) {
			connector, peer := ffuuzzConnectFixture(t, mode)
			dialer := connector.dialer.(ffuuzzCancelDialer)
			fallbackErr := errors.New("fixture fallback dial")
			dials := 0
			connector.Dialer(ffuuzzCancelDialer{func(ctx context.Context) (net.Conn, error) {
				dials++
				if dials == 1 {
					return dialer.dial(ctx)
				}
				if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
					return nil, errors.New("socket remained open on fallback")
				}
				return nil, fallbackErr
			}})
			result := make(chan error, 1)
			go func() { _, err := connector.Connect(context.Background()); result <- err }()
			ffuuzzStartupPacket(t, peer)
			reply := []byte{'N'}
			if mode == SSLModeAllow {
				reply = []byte{'X', 0, 0, 0, 4}
			}
			if _, err := peer.Write(reply); err != nil {
				t.Fatal(err)
			}
			if err := ffuuzzError(t, result); !errors.Is(err, fallbackErr) || dials != 2 {
				t.Fatalf("expected two attempts and the fallback error, got %d: %v", dials, err)
			}
		})
	}
}

func TestFFUUZZConnectAttemptTimeoutKeepsSSLFallback(t *testing.T) {
	connector, peer := ffuuzzConnectFixture(t, SSLModePrefer)
	connector.cfg.ConnectTimeout = 100 * time.Millisecond
	dialer := connector.dialer.(ffuuzzCancelDialer)
	fallbackErr := errors.New("fixture fallback dial")
	dials := 0
	connector.Dialer(ffuuzzCancelDialer{func(ctx context.Context) (net.Conn, error) {
		dials++
		if dials == 1 {
			return dialer.dial(ctx)
		}
		return nil, fallbackErr
	}})
	result := make(chan error, 1)
	go func() { _, err := connector.Connect(context.Background()); result <- err }()
	ffuuzzStartupPacket(t, peer)
	if err := ffuuzzError(t, result); !errors.Is(err, fallbackErr) || dials != 2 {
		t.Fatalf("expected TLS fallback after the first attempt timed out, got %d dials: %v", dials, err)
	}
}

func TestFFUUZZConnectPrefersStandbyWithOneFallback(t *testing.T) {
	connector, _ := ffuuzzConnectFixture(t, SSLModeDisable)
	connector.cfg.TargetSessionAttrs = TargetSessionAttrsPreferStandby
	dials := 0
	dialErr := errors.New("fixture dial failed")
	connector.Dialer(ffuuzzCancelDialer{func(context.Context) (net.Conn, error) {
		dials++
		if dials > 2 {
			t.Fatal("retried the fallback pass")
		}
		return nil, dialErr
	}})
	if _, err := connector.Connect(context.Background()); !errors.Is(err, dialErr) || dials != 2 {
		t.Fatalf("expected two failed attempts, got %d: %v", dials, err)
	}
}

func TestFFUUZZConnectReleasesContextBeforePoolReuse(t *testing.T) {
	connector, peer := ffuuzzConnectFixture(t, SSLModeDisable)
	// A malformed DSN fails during sql.Open only through the registered DriverContext.
	if db, err := sql.Open("postgres", "host='"); err == nil {
		_ = db.Close()
		t.Fatal("registered postgres driver bypassed OpenConnector")
	}
	pool := sql.OpenDB(connector)
	defer pool.Close()
	defer peer.Close()
	result := make(chan error, 1)
	first, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { result <- pool.PingContext(first) }()
	ffuuzzStartupPacket(t, peer)
	if _, err := peer.Write([]byte{'Z', 0, 0, 0, 5, 'I'}); err != nil {
		t.Fatal(err)
	}
	ping := func() {
		t.Helper()
		if kind, query, err := ffuuzzReadMessage(peer); err != nil || kind != 'Q' || query != ";" {
			t.Fatalf("expected ping on original socket, got %q %q: %v", kind, query, err)
		}
		if err := ffuuzzReply(peer, "SELECT 1", 'I'); err != nil {
			t.Fatal(err)
		}
		if err := ffuuzzError(t, result); err != nil {
			t.Fatal(err)
		}
	}
	ping()
	cancel()
	go func() { result <- pool.PingContext(context.Background()) }()
	ping()
}
