package pq

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func ffuuzzExpectMessages(peer net.Conn, tags string) error {
	for i := range tags {
		tag, _, err := ffuuzzReadMessage(peer)
		if err != nil {
			return err
		}
		if tag != tags[i] {
			return fmt.Errorf("expected %q, received %q", tags[i], tag)
		}
	}
	return nil
}

func ffuuzzSendFrame(peer net.Conn, tag byte, payload ...byte) error {
	frame := []byte{tag, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(frame[1:], uint32(4+len(payload)))
	_, err := peer.Write(append(frame, payload...))
	return err
}

type ffuuzzRetryConnector struct {
	next     atomic.Int32
	sessions [2]*conn
}

func (d *ffuuzzRetryConnector) Driver() driver.Driver { return Driver{} }

func (d *ffuuzzRetryConnector) Connect(context.Context) (driver.Conn, error) {
	index := int(d.next.Add(1)) - 1
	if index >= len(d.sessions) {
		return nil, errors.New("unexpected extra connection")
	}
	return d.sessions[index], nil
}

type ffuuzzZeroWriter struct{ net.Conn }

func (ffuuzzZeroWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func ffuuzzReadPreparedUpdate(peer net.Conn, stage string) error {
	if err := ffuuzzExpectMessages(peer, "PDS"); err != nil {
		return err
	}
	switch stage {
	case "before execute":
		return peer.Close()
	case "fatal during prepare":
		if err := ffuuzzSendFrame(peer, 'E', []byte("SFATAL\x00C57P01\x00Mshutdown\x00\x00")...); err != nil {
			return err
		}
		return peer.Close()
	}
	for _, frame := range []struct {
		tag     byte
		payload []byte
	}{{'1', nil}, {'t', []byte{0, 1, 0, 0, 0, 23}}, {'n', nil}, {'Z', []byte{'I'}}} {
		if err := ffuuzzSendFrame(peer, frame.tag, frame.payload...); err != nil {
			return err
		}
	}
	return ffuuzzExpectMessages(peer, "BES")
}

// SQL preparation has no effect. The peer counts execution only after Execute.
func ffuuzzAcceptUpdate(peer net.Conn, binaryParams bool, stage string) (applied bool, err error) {
	if binaryParams {
		err = ffuuzzExpectMessages(peer, "PBDES")
	} else {
		err = ffuuzzReadPreparedUpdate(peer, stage)
	}
	if err != nil || stage == "before execute" || stage == "fatal during prepare" {
		return false, err
	}
	switch stage {
	case "before acknowledgement":
		return true, peer.Close()
	case "truncated frame":
		_, err := peer.Write([]byte{'2', 0})
		if err != nil {
			return true, err
		}
		return true, peer.Close()
	case "fatal response":
		if err := ffuuzzSendFrame(peer, 'E', []byte("SFATAL\x00C57P01\x00Mshutdown\x00\x00")...); err != nil {
			return true, err
		}
		return true, peer.Close()
	}
	if err := ffuuzzSendFrame(peer, '2'); err != nil {
		return true, err
	}
	if err := ffuuzzSendFrame(peer, 'C', []byte("UPDATE 1\x00")...); err != nil {
		return true, err
	}
	return true, peer.Close()
}

func TestFFUUZZPoolDoesNotRetryPossiblyAppliedUpdate(t *testing.T) {
	for _, tc := range []struct {
		stage  string
		binary bool
		retry  bool
	}{
		{stage: "zero write", retry: true},
		{stage: "before execute", retry: true},
		{stage: "fatal during prepare", retry: true},
		{stage: "before acknowledgement"},
		{stage: "truncated frame"},
		{stage: "after command complete"},
		{stage: "fatal response"},
		{stage: "before acknowledgement", binary: true},
	} {
		t.Run(fmt.Sprintf("%s/binary=%t", tc.stage, tc.binary), func(t *testing.T) {
			first, firstPeer := ffuuzzPipeConn(t)
			replacement, replacementPeer := ffuuzzPipeConn(t)
			first.cfg.BinaryParameters = tc.binary
			connector := &ffuuzzRetryConnector{sessions: [2]*conn{first, replacement}}
			db := sql.OpenDB(connector)
			db.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = replacementPeer.Close(); _ = db.Close() })

			const increment = "UPDATE campaigns SET tests_done = tests_done + $1"
			type observed struct {
				applied bool
				err     error
			}
			firstResult := make(chan observed, 1)
			if tc.stage == "zero write" {
				first.c = ffuuzzZeroWriter{first.c}
				firstResult <- observed{}
			} else {
				go func() {
					applied, err := ffuuzzAcceptUpdate(firstPeer, tc.binary, tc.stage)
					firstResult <- observed{applied, err}
				}()
			}
			replacementResult := make(chan error, 1)
			go func() {
				if tc.retry {
					if err := ffuuzzReadPreparedUpdate(replacementPeer, ""); err != nil {
						replacementResult <- err
						return
					}
					if err := ffuuzzSendFrame(replacementPeer, '2'); err != nil {
						replacementResult <- err
						return
					}
					replacementResult <- ffuuzzReply(replacementPeer, "UPDATE 1", 'I')
					return
				}
				if err := ffuuzzExpectMessages(replacementPeer, "Q"); err != nil {
					replacementResult <- err
					return
				}
				replacementResult <- ffuuzzReply(replacementPeer, "SELECT 1", 'I')
			}()

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, err := db.ExecContext(ctx, increment, 1)
			seen := <-firstResult
			if seen.err != nil || seen.applied == tc.retry || first.IsValid() {
				t.Fatalf("first connection: %+v, valid=%v", seen, first.IsValid())
			}
			if tc.retry {
				if err != nil || connector.next.Load() != 2 {
					t.Fatalf("safe retry: %v, connections=%d", err, connector.next.Load())
				}
			} else {
				var lost *connectionLostError
				var fatal *Error
				if !(errors.As(err, &lost) || errors.As(err, &fatal) && fatal.Fatal()) || errors.Is(err, driver.ErrBadConn) || connector.next.Load() != 1 {
					t.Fatalf("uncertain outcome: %v, connections=%d", err, connector.next.Load())
				}
				if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
					t.Fatal(err)
				}
			}
			if err := ffuuzzError(t, replacementResult); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFFUUZZRowsDistinguishLostConnectionFromEnd(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	wire := make(chan error, 1)
	go func() {
		if err := ffuuzzExpectMessages(peer, "Q"); err != nil {
			wire <- err
			return
		}
		header := []byte{0, 1, 'n', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 23, 0, 4, 255, 255, 255, 255, 0, 0}
		if err := ffuuzzSendFrame(peer, 'T', header...); err != nil {
			wire <- err
			return
		}
		if err := ffuuzzSendFrame(peer, 'D', 0, 1, 0, 0, 0, 1, '1'); err != nil {
			wire <- err
			return
		}
		wire <- peer.Close()
	}()
	pool := &ffuuzzRetryConnector{sessions: [2]*conn{c}}
	db := sql.OpenDB(pool)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	if rows.Next() || !errors.Is(rows.Err(), io.EOF) || rows.Err() == io.EOF || c.IsValid() {
		t.Fatalf("lost response looked like normal completion: %v, valid=%v", rows.Err(), c.IsValid())
	}
	if err := ffuuzzError(t, wire); err != nil {
		t.Fatal(err)
	}
}

type ffuuzzWriteThenFail struct {
	net.Conn
	fail bool
}

func (c *ffuuzzWriteThenFail) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if c.fail && err == nil {
		return n, io.ErrClosedPipe
	}
	return n, err
}

func TestFFUUZZTLSWriteErrorMayHaveDeliveredSQL(t *testing.T) {
	c, peer := ffuuzzPipeConn(t)
	raw := &ffuuzzWriteThenFail{Conn: c.c}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute)}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	server := tls.Server(peer, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: privateKey}}, SessionTicketsDisabled: true})
	client := tls.Client(raw, &tls.Config{InsecureSkipVerify: true}) // Ephemeral in-memory fixture.
	c.c, c.buf = client, bufio.NewReader(client)
	querySeen := make(chan error, 1)
	go func() { querySeen <- ffuuzzExpectMessages(server, "Q") }()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	raw.fail = true
	_, err = c.ExecContext(ctx, "UPDATE fixture", nil)
	if !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, driver.ErrBadConn) || c.IsValid() {
		t.Fatalf("TLS delivered the query but reported %v, valid=%v", err, c.IsValid())
	}
	if err := ffuuzzError(t, querySeen); err != nil {
		t.Fatal(err)
	}
}
