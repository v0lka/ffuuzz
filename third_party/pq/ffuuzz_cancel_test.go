package pq

import (
	"bufio"
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type ffuuzzCancelDialer struct {
	dial func(context.Context) (net.Conn, error)
}

func (d ffuuzzCancelDialer) Dial(string, string) (net.Conn, error) {
	return d.dial(context.Background())
}
func (d ffuuzzCancelDialer) DialTimeout(_ string, _ string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.dial(ctx)
}
func (d ffuuzzCancelDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return d.dial(ctx)
}

func ffuuzzPipeConn(t *testing.T) (*conn, net.Conn) {
	t.Helper()
	client, peer := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = peer.Close() })
	return &conn{c: client, transport: client, buf: bufio.NewReader(client), txnStatus: txnStatusIdle,
		cfg: Config{SSLMode: SSLModeDisable}, pid: 1, secretKey: []byte{0, 0, 0, 1},
		dialer: ffuuzzCancelDialer{func(context.Context) (net.Conn, error) { return nil, errors.New("synthetic cancel dial failure") }}}, peer
}

func ffuuzzReadMessage(peer net.Conn) (byte, string, error) {
	var header [5]byte
	if _, err := io.ReadFull(peer, header[:]); err != nil {
		return 0, "", err
	}
	size := int(binary.BigEndian.Uint32(header[1:])) - 4
	if size < 0 || size > 1<<20 {
		return 0, "", errors.New("invalid fixture frame")
	}
	payload := make([]byte, size)
	_, err := io.ReadFull(peer, payload)
	return header[0], strings.TrimSuffix(string(payload), "\x00"), err
}

func ffuuzzReply(peer net.Conn, tag string, status byte) error {
	payload := append([]byte(tag), 0)
	packet := []byte{'C', 0, 0, 0, 0}
	binary.BigEndian.PutUint32(packet[1:], uint32(len(payload)+4))
	packet = append(packet, payload...)
	packet = append(packet, 'Z', 0, 0, 0, 5, status)
	_, err := peer.Write(packet)
	return err
}

func ffuuzzError(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("driver I/O did not stop")
		return nil
	}
}

// Every context entry point must interrupt an original write, not just signal a second socket.
func TestFFUUZZCancellationInterruptsBlockedWrites(t *testing.T) {
	operations := map[string]func(context.Context, *conn) error{
		"begin": func(ctx context.Context, c *conn) error { _, err := c.BeginTx(ctx, driver.TxOptions{}); return err },
		"exec": func(ctx context.Context, c *conn) error {
			_, err := c.ExecContext(ctx, "UPDATE fixture", nil)
			return err
		},
		"query": func(ctx context.Context, c *conn) error {
			_, err := c.QueryContext(ctx, "SELECT fixture", nil)
			return err
		},
		"prepare": func(ctx context.Context, c *conn) error {
			_, err := c.PrepareContext(ctx, "SELECT fixture")
			return err
		},
		"ping":            func(ctx context.Context, c *conn) error { return c.Ping(ctx) },
		"statement exec":  func(ctx context.Context, c *conn) error { _, err := (&stmt{cn: c}).ExecContext(ctx, nil); return err },
		"statement query": func(ctx context.Context, c *conn) error { _, err := (&stmt{cn: c}).QueryContext(ctx, nil); return err },
		"copy exec": func(ctx context.Context, c *conn) error {
			c.txnStatus = txnStatusIdleInTransaction
			copy := &copyin{cn: c, buffer: []byte{'d', 0, 0, 0, 0}}
			_, err := copy.ExecContext(ctx, []driver.NamedValue{{Value: strings.Repeat("x", ciBufferSize)}})
			return err
		},
		"copy data": func(ctx context.Context, c *conn) error {
			c.txnStatus = txnStatusIdleInTransaction
			copy := &copyin{cn: c, buffer: []byte{'d', 0, 0, 0, 0}}
			_, err := copy.CopyData(ctx, strings.Repeat("x", ciBufferSize))
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			c, _ := ffuuzzPipeConn(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- operation(ctx, c) }()
			err := ffuuzzError(t, result)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, driver.ErrBadConn) || c.IsValid() {
				t.Fatalf("cancellation or pool invalidation lost: %v, valid=%v", err, c.IsValid())
			}
			if err := c.ResetSession(context.Background()); err != driver.ErrBadConn {
				t.Fatalf("canceled transport reused: %v", err)
			}
		})
	}
}

func TestFFUUZZCanceledBeginDoesNotWriteOrPoisonUnusedConnection(t *testing.T) {
	c, _ := ffuuzzPipeConn(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.BeginTx(ctx, driver.TxOptions{})
	if err != context.Canceled || !c.IsValid() {
		t.Fatal(err, c.IsValid())
	}
}

// CancelRequest acknowledgement cannot be relied on to release the original read.
func TestFFUUZZCancelRequestDoesNotDelayPhysicalAbort(t *testing.T) {
	for _, acknowledge := range []bool{true, false} {
		t.Run(map[bool]string{true: "acknowledged", false: "stalled acknowledgement"}[acknowledge], func(t *testing.T) {
			c, peer := ffuuzzPipeConn(t)
			cancelClient, cancelPeer := net.Pipe()
			t.Cleanup(func() { _ = cancelClient.Close(); _ = cancelPeer.Close() })
			c.dialer = ffuuzzCancelDialer{func(context.Context) (net.Conn, error) { return cancelClient, nil }}
			querySeen, originalClosed, cancelSeen := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				_, _, err := ffuuzzReadMessage(peer)
				if err != nil {
					return
				}
				close(querySeen)
				var byte [1]byte
				_, _ = peer.Read(byte[:])
				close(originalClosed)
			}()
			go func() {
				var packet [16]byte
				_, err := io.ReadFull(cancelPeer, packet[:])
				if acknowledge {
					_ = cancelPeer.Close()
				}
				cancelSeen <- err
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { _, err := c.ExecContext(ctx, "UPDATE fixture", nil); result <- err }()
			select {
			case <-querySeen:
			case <-time.After(time.Second):
				t.Fatal("query not sent")
			}
			cancel()
			select {
			case <-originalClosed:
			case <-time.After(200 * time.Millisecond):
				t.Fatal("original transport waited for CancelRequest")
			}
			if err := ffuuzzError(t, cancelSeen); err != nil {
				t.Fatal(err)
			}
			// An unacknowledged cancel exchange still has a finite budget.
			if err := ffuuzzError(t, result); err != context.Canceled {
				t.Fatal(err)
			}
		})
	}
}

func TestFFUUZZCancelExchangeBoundsEveryNetworkPhase(t *testing.T) {
	for _, phase := range []string{"write", "read", "ssl response", "tls handshake"} {
		t.Run(phase, func(t *testing.T) {
			c, _ := ffuuzzPipeConn(t)
			client, peer := net.Pipe()
			t.Cleanup(func() { _ = client.Close(); _ = peer.Close() })
			c.dialer = ffuuzzCancelDialer{func(context.Context) (net.Conn, error) { return client, nil }}
			if phase == "ssl response" || phase == "tls handshake" {
				c.cfg.SSLMode = SSLModeRequire
			}
			serverDone := make(chan struct{})
			if phase != "write" {
				go func() {
					defer close(serverDone)
					size := 16
					if phase != "read" {
						size = 8
					}
					packet := make([]byte, size)
					if _, err := io.ReadFull(peer, packet); err != nil {
						return
					}
					if phase == "tls handshake" {
						if _, err := peer.Write([]byte{'S'}); err != nil {
							return
						}
					}
					_, _ = io.Copy(io.Discard, peer)
				}()
			} else {
				close(serverDone)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- c.cancel(ctx) }()
			if err := ffuuzzError(t, result); err == nil {
				t.Fatal("stalled cancel exchange succeeded")
			}
			select {
			case <-serverDone:
			case <-time.After(time.Second):
				t.Fatal("cancel transport remained open")
			}
		})
	}
}

type ffuuzzProtocolCloseTrap struct {
	net.Conn
	calls atomic.Int32
}

func (c *ffuuzzProtocolCloseTrap) Close() error {
	c.calls.Add(1)
	return errors.New("protocol close must not run during physical abort")
}
func TestFFUUZZCancellationBypassesProtocolClose(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	trap := &ffuuzzProtocolCloseTrap{Conn: c.c}
	c.c = trap
	ctx, cancel := context.WithCancel(context.Background())
	finish := c.watchCancel(ctx)
	cancel()
	var data [1]byte
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(data[:]); err != io.EOF {
		t.Fatal("raw socket was not closed", err)
	}
	finish()
	if trap.calls.Load() != 0 || c.IsValid() {
		t.Fatal("cancellation used protocol-level Close", trap.calls.Load())
	}
}

func TestFFUUZZFinishedWatcherCannotAffectNextLease(t *testing.T) {
	c, _ := ffuuzzPipeConn(t)
	for i := 0; i < 200; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		finish := c.watchCancel(ctx)
		finish()
		finish()
		cancel()
	}
	if !c.IsValid() {
		t.Fatal("finished watcher poisoned its successor")
	}
}

func TestFFUUZZLostCommitAcknowledgementIsNotRollbackOrRetry(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	committed := make(chan struct{})
	go func() {
		_, _, err := ffuuzzReadMessage(peer)
		if err != nil {
			return
		}
		if err := ffuuzzReply(peer, "BEGIN", 'T'); err != nil {
			return
		}
		_, query, err := ffuuzzReadMessage(peer)
		if err == nil && query == "COMMIT" {
			close(committed)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := c.BeginTx(ctx, driver.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- tx.Commit() }()
	select {
	case <-committed:
	case <-time.After(time.Second):
		t.Fatal("COMMIT not sent")
	}
	cancel()
	if err := ffuuzzError(t, result); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatal("uncertain commit became success or retryable", err)
	}
	if c.txnFinish != nil || c.IsValid() {
		t.Fatal("transaction watcher or invalid transport was retained")
	}
}

func TestFFUUZZSuccessfulTransactionRetainsConnectionAfterContextCancellation(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	serverDone := make(chan error, 1)
	go func() {
		for _, reply := range []struct {
			tag   string
			state byte
		}{{"BEGIN", 'T'}, {"COMMIT", 'I'}, {"UPDATE 1", 'I'}} {
			if _, _, err := ffuuzzReadMessage(peer); err != nil {
				serverDone <- err
				return
			}
			if err := ffuuzzReply(peer, reply.tag, reply.state); err != nil {
				serverDone <- err
				return
			}
		}
		serverDone <- nil
	}()
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := c.BeginTx(ctx, driver.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err = c.ExecContext(context.Background(), "UPDATE fixture", nil); err != nil {
		t.Fatal("late transaction cancellation affected next lease", err)
	}
	if err = ffuuzzError(t, serverDone); err != nil {
		t.Fatal(err)
	}
	if !c.IsValid() || c.txnFinish != nil {
		t.Fatal("successful transaction was not reusable")
	}
}

// Rows keep the operation watcher until the response has been drained or closed.
func TestFFUUZZRowsNextRetainsPhysicalCancellation(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	go func() {
		if _, _, err := ffuuzzReadMessage(peer); err != nil {
			return
		}
		// Zero-column row description followed by one zero-column row.
		_, _ = peer.Write([]byte{'T', 0, 0, 0, 6, 0, 0, 'D', 0, 0, 0, 6, 0, 0})
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := c.QueryContext(ctx, "SELECT fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = rows.Next(nil); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- rows.Next(nil) }()
	cancel()
	if err = ffuuzzError(t, result); err != context.Canceled {
		t.Fatal(err)
	}
	if err = rows.Close(); err != context.Canceled {
		t.Fatal(err)
	}
	if c.IsValid() {
		t.Fatal("stream cancellation left reusable transport")
	}
}

func TestFFUUZZFailedBeginStopsWatcherWithoutPoisoningConnection(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	done := make(chan error, 1)
	go func() {
		if _, _, err := ffuuzzReadMessage(peer); err != nil {
			done <- err
			return
		}
		body := []byte("SERROR\x00C25001\x00Msynthetic BEGIN rejection\x00\x00")
		packet := []byte{'E', 0, 0, 0, 0}
		binary.BigEndian.PutUint32(packet[1:], uint32(len(body)+4))
		packet = append(packet, body...)
		packet = append(packet, 'Z', 0, 0, 0, 5, 'I')
		if _, err := peer.Write(packet); err != nil {
			done <- err
			return
		}
		if _, _, err := ffuuzzReadMessage(peer); err != nil {
			done <- err
			return
		}
		done <- ffuuzzReply(peer, "UPDATE 1", 'I')
	}()
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := c.BeginTx(ctx, driver.TxOptions{}); err == nil {
		t.Fatal("synthetic server rejection lost")
	}
	cancel()
	if _, err := c.ExecContext(context.Background(), "UPDATE fixture", nil); err != nil {
		t.Fatal("failed BEGIN retained a watcher", err)
	}
	if err := ffuuzzError(t, done); err != nil {
		t.Fatal(err)
	}
	if !c.IsValid() || c.txnFinish != nil {
		t.Fatal("failed BEGIN poisoned idle connection")
	}
}

func TestFFUUZZCancellationInterruptsStalledResponseReads(t *testing.T) {
	operations := map[string]func(context.Context, *conn) error{
		"begin": func(ctx context.Context, c *conn) error { _, err := c.BeginTx(ctx, driver.TxOptions{}); return err },
		"exec": func(ctx context.Context, c *conn) error {
			_, err := c.ExecContext(ctx, "UPDATE fixture", nil)
			return err
		},
		"query": func(ctx context.Context, c *conn) error {
			_, err := c.QueryContext(ctx, "SELECT fixture", nil)
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			c, peer := ffuuzzPipeConn(t)
			entered := make(chan error, 1)
			go func() { _, _, err := ffuuzzReadMessage(peer); entered <- err }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- operation(ctx, c) }()
			if err := ffuuzzError(t, entered); err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := ffuuzzError(t, result); err != context.Canceled || errors.Is(err, driver.ErrBadConn) {
				t.Fatal("response read not interrupted safely", err)
			}
		})
	}
}

func TestFFUUZZCopyFlushContextInterruptsResponseReader(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	c.txnStatus = txnStatusIdleInTransaction
	c.inProgress.Store(true)
	c.copyReader.Store(true)
	copy := &copyin{cn: c, buffer: []byte{'d', 0, 0, 0, 0}, done: make(chan bool, 1)}
	go copy.resploop()
	entered := make(chan error, 1)
	go func() {
		for i := 0; i < 2; i++ {
			if _, _, err := ffuuzzReadMessage(peer); err != nil {
				entered <- err
				return
			}
		}
		entered <- nil
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := copy.ExecContext(ctx, nil); result <- err }()
	if err := ffuuzzError(t, entered); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := ffuuzzError(t, result); err != context.Canceled {
		t.Fatal("COPY flush did not stop its reader", err)
	}
	if c.IsValid() || c.copyReader.Load() {
		t.Fatal("COPY reader survived canceled flush")
	}
}
