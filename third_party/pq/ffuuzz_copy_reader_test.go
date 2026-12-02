package pq

import (
	"bufio"
	"context"
	"database/sql/driver"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"
)

type ffuuzzHeldStatus struct {
	net.Conn
	entered, release chan struct{}
}

func (c *ffuuzzHeldStatus) Read(data []byte) (int, error) {
	n, err := c.Conn.Read(data)
	if n == 1 && data[0] == 'T' {
		close(c.entered)
		<-c.release
	}
	return n, err
}

// The COPY reader owns status through the complete ReadyForQuery body, not just its header.
func TestFFUUZZCopyRollbackRetainsReaderOwnership(t *testing.T) {
	for _, holdBody := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending body", true: "body read before status update"}[holdBody], func(t *testing.T) {
			c, peer := ffuuzzPipeConn(t)
			c.txnStatus = txnStatusIdleInTransaction
			wrapped := &ffuuzzHeldStatus{Conn: c.c, entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(wrapped.release) })
			defer release()
			if holdBody {
				c.c = wrapped
				c.buf = bufio.NewReader(wrapped)
			}
			prepared := make(chan error, 1)
			go func() {
				if _, _, err := ffuuzzReadMessage(peer); err != nil {
					prepared <- err
					return
				}
				_, err := peer.Write([]byte{'G', 0, 0, 0, 7, 0, 0, 0})
				prepared <- err
			}()
			statement, err := c.PrepareContext(context.Background(), "COPY fixture FROM STDIN")
			if err != nil {
				t.Fatal(err)
			}
			copy := statement.(*copyin)
			if err = ffuuzzError(t, prepared); err != nil {
				t.Fatal(err)
			}
			if _, err = peer.Write([]byte{'Z', 0, 0, 0, 5}); err != nil {
				t.Fatal(err)
			}
			until := time.Now().Add(time.Second)
			for c.inProgress.Load() && time.Now().Before(until) {
				runtime.Gosched()
			}
			if c.inProgress.Load() || !c.copyReader.Load() {
				t.Fatal("fixture did not hold COPY status ownership")
			}
			if holdBody {
				if _, err = peer.Write([]byte{'T'}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-wrapped.entered:
				case <-time.After(time.Second):
					t.Fatal("status body not intercepted")
				}
			}
			rolled := make(chan error, 1)
			go func() { rolled <- c.Rollback() }()
			_ = peer.SetReadDeadline(time.Now().Add(time.Second))
			var next [1]byte
			if n, err := peer.Read(next[:]); n != 0 || err != io.EOF {
				t.Fatalf("ordinary SQL raced COPY response ownership: n=%d, err=%v", n, err)
			}
			if err = ffuuzzError(t, rolled); err != driver.ErrBadConn {
				t.Fatal("COPY rollback did not discard its transport", err)
			}
			release()
			select {
			case <-copy.done:
			case <-time.After(time.Second):
				t.Fatal("COPY response owner did not exit")
			}
			if c.copyReader.Load() {
				t.Fatal("COPY response ownership not released")
			}
		})
	}
}
