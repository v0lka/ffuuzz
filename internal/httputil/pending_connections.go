package httputil

import (
	"net"
	"net/http"
	"sync"
)

// PendingConnections owns sockets that have not entered an HTTP handler. The
// zero value is ready to use; active requests remain owned by http.Server.
type PendingConnections struct {
	mu      sync.Mutex
	closing bool
	pending map[net.Conn]struct{}
}

func (p *PendingConnections) Track(conn net.Conn, state http.ConnState) {
	p.mu.Lock()
	reject := p.closing && state == http.StateNew
	if state == http.StateNew && !reject {
		if p.pending == nil {
			p.pending = make(map[net.Conn]struct{})
		}
		p.pending[conn] = struct{}{}
	} else {
		delete(p.pending, conn)
	}
	p.mu.Unlock()
	// Accept may race shutdown after its snapshot of pending connections.
	if reject {
		_ = conn.Close()
	}
}

// net/http retains silent StateNew sockets for at least five seconds. Closing
// these unclaimed connections preserves the shutdown budget for accepted work.
func (p *PendingConnections) StopAdmission() {
	p.mu.Lock()
	p.closing = true
	pending := p.pending
	p.pending = nil
	p.mu.Unlock()
	for conn := range pending {
		_ = conn.Close()
	}
}
