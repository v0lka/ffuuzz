package mitm

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// CONNECT authenticates the proxy tunnel. Authorization used by the target
// remains untouched; proxy credentials are never forwarded or recorded.
func (p *Proxy) authorized(w http.ResponseWriter, r *http.Request) bool {
	if p.cfg.AuthToken == "" {
		r.Header.Del("Proxy-Authorization")
		return true
	}
	want := sha256.Sum256([]byte(p.cfg.AuthToken))
	values := r.Header.Values("Proxy-Authorization")
	provided := ""
	if len(values) == 1 && strings.HasPrefix(values[0], "Bearer ") {
		provided = strings.TrimPrefix(values[0], "Bearer ")
	}
	got := sha256.Sum256([]byte(provided))
	if subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
		w.Header().Set("Proxy-Authenticate", `Bearer realm="ffuuzz"`)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return false
	}
	r.Header.Del("Proxy-Authorization")
	return true
}
