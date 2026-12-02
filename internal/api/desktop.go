package api

import (
	"errors"
	"net"
	"net/http"
)

// Recorded data and exported HTML must never become executable native-window content.
const desktopContentPolicy = "default-src 'self'; base-uri 'none'; object-src 'none'; frame-src 'none'; frame-ancestors 'none'; connect-src 'self'; img-src 'self' data: blob:; font-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; form-action 'self'"

// Serve uses the listener retained during startup, without a port-selection race.
func (s *Server) Serve(listener net.Listener) error {
	if s.accessErr != nil {
		return s.accessErr
	}
	if listener == nil || listener.Addr().String() != s.httpServer.Addr {
		return errors.New("API listener does not match its configured address")
	}
	if s.httpServer.TLSConfig != nil {
		return s.httpServer.ServeTLS(listener, "", "")
	}
	return s.httpServer.Serve(listener)
}

// Activity is advisory; shutdown still owns admission and draining after confirmation.
func (s *Server) ActiveDesktopRequests() int64 { return s.desktopRequests.Load() }

func (s *Server) desktopHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			s.desktopRequests.Add(1)
			defer s.desktopRequests.Add(-1)
		}
		next.ServeHTTP(w, r)
	})
}
