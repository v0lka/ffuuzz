package mitm

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
)

// Exercise the actual forwarding transport against a private, untrusted CA.
func TestUpstreamTLSRequiresExplicitOptOut(t *testing.T) {
	var reached atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	for _, skip := range []bool{false, true} {
		proxy := New(Config{TLSSkipVerify: skip, Logger: zerolog.Nop()})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, upstream.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := proxy.transport.RoundTrip(req)
		if skip {
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
		} else {
			var unknown x509.UnknownAuthorityError
			if !errors.As(err, &unknown) {
				t.Fatalf("expected untrusted CA error, got %v", err)
			}
		}
		proxy.transport.CloseIdleConnections()
		proxy.cancel()
	}
	if reached.Load() != 1 {
		t.Fatalf("untrusted request reached upstream: %d calls", reached.Load())
	}
}
