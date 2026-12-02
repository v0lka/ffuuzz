package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"ffuuzz/internal/config"
	"ffuuzz/internal/httputil"
)

// controlAccess guards the actual HTTP server, including metrics and health.
// The private Gin router remains independent of the listener's access policy.
func controlAccess(next http.Handler, cfg ServerConfig) (http.Handler, error) {
	err := config.ValidateAPIAccess(cfg.Addr, cfg.APIToken, cfg.APIOrigins)
	if cfg.Desktop {
		host, port, splitErr := net.SplitHostPort(cfg.Addr)
		if splitErr != nil || host != "127.0.0.1" || port == "0" || cfg.APIToken == "" || cfg.TLS != nil {
			err = errors.New("desktop API requires a pinned authenticated loopback listener")
		}
	}
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			accessError(w, 503, "API_ACCESS_UNCONFIGURED", "API access is not configured")
		}), err
	}
	host, port, _ := net.SplitHostPort(cfg.Addr)
	local := config.LocalAPIHost(host)
	want := sha256.Sum256([]byte(cfg.APIToken))
	origins := map[string]bool{}
	for _, raw := range cfg.APIOrigins {
		origin, _ := config.NormalizeAPIOrigin(raw)
		origins[origin] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "same-origin")
		if cfg.Desktop {
			// A native window may load only this already-bound application's origin.
			if r.Host != cfg.Addr {
				accessError(w, 403, "HOST_NOT_ALLOWED", "Host is not allowed")
				return
			}
			w.Header().Set("Content-Security-Policy", desktopContentPolicy)
		}
		// MCP has its own token and exact Origin policy; REST credentials must
		// neither replace nor accidentally bypass that independent boundary.
		if r.URL.Path == "/mcp" {
			next.ServeHTTP(w, r)
			return
		}
		scheme, defaultPort := "http", "80"
		if r.TLS != nil {
			scheme, defaultPort = "https", "443"
		}
		requestOrigin, parseErr := config.NormalizeAPIOrigin(scheme + "://" + r.Host)
		if parseErr != nil || strings.ContainsAny(r.Host, "/?#@") {
			accessError(w, 403, "HOST_NOT_ALLOWED", "Host is not allowed")
			return
		}
		u, _ := url.Parse(requestOrigin)
		requestPort := u.Port()
		if requestPort == "" {
			requestPort = defaultPort
		}
		if local && (!config.LocalAPIHost(u.Hostname()) || port != "0" && requestPort != port) {
			accessError(w, 403, "HOST_NOT_ALLOWED", "Host is not allowed")
			return
		}
		protected := strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" || r.URL.Path == "/metrics" || r.URL.Path == "/healthz"
		if !protected {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		allowedOrigin := func(raw string) bool {
			origin, err := config.NormalizeAPIOrigin(raw)
			if err != nil {
				return false
			}
			if cfg.Desktop {
				return origin == "http://"+cfg.Addr
			}
			if origins[origin] {
				return true
			}
			// Only the configured local listener supplies implicit browser
			// origins. A wildcard network bind never trusts caller-supplied Host.
			if !local {
				return false
			}
			candidate, _ := url.Parse(origin)
			p := candidate.Port()
			if p == "" {
				if candidate.Scheme == "https" {
					p = "443"
				} else {
					p = "80"
				}
			}
			return candidate.Scheme == scheme && config.LocalAPIHost(candidate.Hostname()) && p == requestPort
		}
		origin := r.Header.Get("Origin")
		if len(r.Header.Values("Origin")) > 1 || origin != "" && !allowedOrigin(origin) || origin == "" && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			accessError(w, 403, "ORIGIN_NOT_ALLOWED", "Origin is not allowed")
			return
		}
		if origin == "" && r.Referer() != "" {
			ref, err := url.Parse(r.Referer())
			if err != nil || !allowedOrigin(ref.Scheme+"://"+ref.Host) {
				accessError(w, 403, "ORIGIN_NOT_ALLOWED", "Origin is not allowed")
				return
			}
		}
		if cfg.APIToken == "" {
			peer, _, err := net.SplitHostPort(r.RemoteAddr)
			ip := net.ParseIP(peer)
			if err != nil || ip == nil || !ip.IsLoopback() {
				accessError(w, 403, "LOCAL_ACCESS_ONLY", "API is available only on this computer")
				return
			}
		} else {
			auth := r.Header.Get("Authorization")
			got := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
			if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="ffuuzz-api"`)
				accessError(w, 401, "AUTHENTICATION_REQUIRED", "API token is required")
				return
			}
		}
		next.ServeHTTP(w, r)
	}), nil
}

func accessError(w http.ResponseWriter, status int, code, message string) {
	requestID := httputil.NewRequestID()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": message, "request_id": requestID})
}
