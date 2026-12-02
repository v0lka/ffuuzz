package mcp

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

// HTTP exposes only authenticated Streamable HTTP. Origin comparison is exact
// and independent of caller-controlled Host; the SDK also retains rebinding protection.
func (s *Server) HTTP(token string, origins []string) http.Handler {
	allowed := map[string]bool{}
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/") {
			allowed[u.Scheme+"://"+u.Host] = true
		}
	}
	// SSE carries request-scoped progress before the final tool response.
	transport := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.SDK }, &sdk.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: operations.MaxImportBytes + (1 << 20), SessionTimeout: 5 * time.Minute, PropagateRequestCancellation: true})
	want := sha256.Sum256([]byte(token))
	bulk, small := make(chan struct{}, 4), make(chan struct{}, 16)
	control := make(chan struct{}, 4)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if len(token) < 32 {
			http.Error(w, "MCP HTTP is not configured", http.StatusServiceUnavailable)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !allowed[origin] {
			http.Error(w, "Origin is not allowed", http.StatusForbidden)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ffuuzz-mcp"`)
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		got := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			lane := bulk
			if r.ContentLength >= 0 && r.ContentLength <= 64<<10 {
				lane = small
			}
			select {
			case lane <- struct{}{}:
				defer func() { <-lane }()
			default:
				// Keep stop/cancel reachable while observers occupy ordinary slots.
				select {
				case control <- struct{}{}:
					defer func() { <-control }()
				default:
					http.Error(w, "MCP request capacity reached", http.StatusServiceUnavailable)
					return
				}
				if !readControlRequest(w, r) {
					http.Error(w, "MCP request capacity reached", http.StatusServiceUnavailable)
					return
				}
			}
		}
		transport.ServeHTTP(&streamWriter{ResponseWriter: w}, r)
	})
}
