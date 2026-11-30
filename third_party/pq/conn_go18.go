package pq

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/lib/pq/internal/proto"
)

const watchCancelDialContextTimeout = time.Second

// Implement the "QueryerContext" interface
func (cn *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	finish := cn.watchCancel(ctx)
	r, err := cn.query(query, args)
	if err != nil {
		if finish != nil {
			finish()
		}
		return nil, cn.operationError(err)
	}
	r.finish = finish
	return r, nil
}

// Implement the "ExecerContext" interface
func (cn *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	list := make([]driver.Value, len(args))
	for i, nv := range args {
		list[i] = nv.Value
	}

	if finish := cn.watchCancel(ctx); finish != nil {
		defer finish()
	}

	result, err := cn.Exec(query, list)
	return result, cn.operationError(err)
}

// Implement the "ConnPrepareContext" interface
func (cn *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if finish := cn.watchCancel(ctx); finish != nil {
		defer finish()
	}
	statement, err := cn.Prepare(query)
	return statement, cn.operationError(err)
}

// Implement the "ConnBeginTx" interface
func (cn *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var mode string
	switch sql.IsolationLevel(opts.Isolation) {
	case sql.LevelDefault:
		// Don't touch mode: use the server's default
	case sql.LevelReadUncommitted:
		mode = " ISOLATION LEVEL READ UNCOMMITTED"
	case sql.LevelReadCommitted:
		mode = " ISOLATION LEVEL READ COMMITTED"
	case sql.LevelRepeatableRead:
		mode = " ISOLATION LEVEL REPEATABLE READ"
	case sql.LevelSerializable:
		mode = " ISOLATION LEVEL SERIALIZABLE"
	default:
		return nil, fmt.Errorf("pq: isolation level not supported: %d", opts.Isolation)
	}
	if opts.ReadOnly {
		mode += " READ ONLY"
	} else {
		mode += " READ WRITE"
	}

	// BEGIN can block before database/sql receives a transaction.
	finish := cn.watchCancel(ctx)
	tx, err := cn.begin(mode)
	if err != nil {
		if finish != nil {
			finish()
		}
		return nil, cn.operationError(err)
	}
	cn.txnFinish = finish
	return tx, nil
}

func (cn *conn) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if finish := cn.watchCancel(ctx); finish != nil {
		defer finish()
	}
	rows, err := cn.simpleQuery(";")
	if err != nil {
		return cn.operationError(driver.ErrBadConn)
	}
	_ = rows.Close()
	return nil
}

func (cn *conn) watchCancel(ctx context.Context) func() {
	if done := ctx.Done(); done != nil {
		finished, exited := make(chan struct{}), make(chan struct{})
		var state atomic.Uint32 // 0: active, 1: finished, 2: cancellation owns the socket.
		go func() {
			defer close(exited)
			select {
			case <-done:
				if !state.CompareAndSwap(0, 2) {
					return
				}
				// Abort the raw socket before any best-effort network cancellation.
				cn.err.set(ctx.Err())
				_ = cn.closeTransport()
				request, cancel := context.WithTimeout(context.Background(), watchCancelDialContextTimeout)
				defer cancel()
				_ = cn.cancel(request)
			case <-finished:
			}
		}()
		return func() {
			if state.CompareAndSwap(0, 1) {
				close(finished)
			}
			// A completed lease never leaves a watcher that can affect its successor.
			<-exited
		}
	}
	return nil
}

func (cn *conn) closeTransport() error {
	if cn.transport != nil {
		return cn.transport.Close()
	}
	return cn.c.Close()
}

// An interrupted effect must not become ErrBadConn and trigger an automatic retry.
func (cn *conn) operationError(err error) error {
	if err != nil {
		switch cause := cn.err.getForNext(); cause {
		case context.Canceled, context.DeadlineExceeded:
			return cause
		}
	}
	return err
}

func (cn *conn) cancel(ctx context.Context) error {
	// Use a copy since a new connection is created here. This is necessary
	// because cancel is called from a goroutine in watchCancel.
	cfg := cn.cfg.Clone()
	if cfg.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.ConnectTimeout)
		defer cancel()
	}

	c, err := dial(ctx, cn.dialer, cfg)
	if err != nil {
		return err
	}
	// Bound TLS negotiation, writes and acknowledgement reads as well as dialing.
	aborted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = c.Close(); close(aborted) })
	defer func() {
		if !stop() {
			<-aborted
		}
		_ = c.Close()
	}()

	cn2 := conn{c: c}
	err = cn2.ssl(cfg, cfg.SSLMode)
	if err != nil {
		return err
	}

	w := cn2.writeBuf(0)
	w.int32(proto.CancelRequestCode)
	w.int32(cn.pid)
	w.bytes(cn.secretKey)
	if err := cn2.sendStartupPacket(w); err != nil {
		return err
	}

	// Read until EOF to ensure that the server received the cancel.
	_, err = io.Copy(io.Discard, cn2.c)
	return err
}

// Implement the "StmtQueryContext" interface
func (st *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	finish := st.cn.watchCancel(ctx)
	r, err := st.query(args)
	if err != nil {
		if finish != nil {
			finish()
		}
		return nil, st.cn.operationError(err)
	}
	r.finish = finish
	return r, nil
}

// Implement the "StmtExecContext" interface
func (st *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if finish := st.cn.watchCancel(ctx); finish != nil {
		defer finish()
	}
	if err := st.cn.err.get(); err != nil {
		return nil, st.cn.operationError(err)
	}

	err := st.exec(args)
	if err != nil {
		return nil, st.cn.handleError(err)
	}
	res, _, err := st.cn.readExecuteResponse("simple query")
	return res, st.cn.handleError(err)
}
