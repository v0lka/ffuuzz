package db

import (
	"context"
	"net"
	"time"
)

// The migration pool owns its sockets; canceling startup interrupts all library SQL.
type migrationDialer struct{ parent context.Context }

func (d migrationDialer) Dial(network, address string) (_ net.Conn, storageErr error) {
	defer normalizeStorageError(&storageErr)
	return d.DialContext(context.Background(), network, address)
}
func (d migrationDialer) DialTimeout(network, address string, timeout time.Duration) (_ net.Conn, storageErr error) {
	defer normalizeStorageError(&storageErr)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}
func (d migrationDialer) DialContext(ctx context.Context, network, address string) (_ net.Conn, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := d.parent.Err(); err != nil {
		return nil, err
	}
	dial, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(d.parent, cancel)
	defer stop()
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dial, network, address)
	if err != nil {
		return nil, err
	}
	closeOnCancel := context.AfterFunc(d.parent, func() { _ = conn.Close() })
	return &migrationConnection{Conn: conn, stop: closeOnCancel}, nil
}

type migrationConnection struct {
	net.Conn
	stop func() bool
}

func (c *migrationConnection) Close() (storageErr error) {
	defer normalizeStorageError(&storageErr)
	c.stop()
	return c.Conn.Close()
}
