package db

import (
	"context"
	"errors"
	"github.com/rs/zerolog"
	"net"
	"testing"
	"time"
)

// Library SQL may use Background; the migration socket still follows startup cancellation.
func TestMigrationTransportCancellationInterruptsBlockedRead(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := (migrationDialer{parent: ctx}).DialContext(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	peer := <-accepted
	defer func() { _ = peer.Close() }()
	done := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 1)); done <- err }()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled migration kept its socket")
		}
	case <-time.After(time.Second):
		t.Fatal("migration cancellation did not interrupt I/O")
	}
	if _, err = (migrationDialer{parent: ctx}).Dial("tcp", listener.Addr().String()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDatabaseStartupHonorsAlreadyCanceledParent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d, err := OpenRuntimeContext(ctx, "postgres://invalid.invalid/db", zerolog.Nop()); d != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("startup ignored cancellation", err)
	}
}
