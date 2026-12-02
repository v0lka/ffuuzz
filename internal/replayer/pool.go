package replayer

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"reflect"

	"ffuuzz/internal/traffic"
)

// Share connection pools, never cookie jars or extracted variables. Clone once
// rather than mutating http.DefaultTransport (also used by unrelated clients).
// MaxConnsPerHost bounds idle + active connections; process replay admission is
// normally much narrower. The framing transport still uses a fresh connection.
var replayTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = replayProxy
	t.MaxIdleConns = 128
	t.MaxIdleConnsPerHost = 32
	t.MaxConnsPerHost = 1024
	// Preserve Go's existing 10 MiB parsing ceiling, independently of retained bytes.
	t.MaxResponseHeaderBytes = 10 << 20
	return t
}()

func replayProxy(req *http.Request) (*url.URL, error) {
	if traffic.HTTPGuardFromContext(req.Context()) != nil {
		return nil, nil
	}
	return http.ProxyFromEnvironment(req)
}

// Compare only the package's named function, never arbitrary closure identity.
// A transport copied from NewTransport keeps this exact guard-aware callback.
func usesReplayProxy(proxy func(*http.Request) (*url.URL, error)) bool {
	return proxy != nil && reflect.ValueOf(proxy).Pointer() == reflect.ValueOf(replayProxy).Pointer()
}

// NewTransport owns a pool for one runtime; opt-out never mutates the secure default.
func NewTransport(tlsSkipVerify bool) *http.Transport {
	transport := replayTransport.Clone()
	tlsConfig := &tls.Config{}
	if transport.TLSClientConfig != nil {
		tlsConfig = transport.TLSClientConfig.Clone()
	}
	tlsConfig.InsecureSkipVerify = tlsSkipVerify
	transport.TLSClientConfig = tlsConfig
	return transport
}
