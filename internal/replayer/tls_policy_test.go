package replayer

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Each isolated replay retains the runtime's TLS policy without changing other runtimes.
func TestIsolatedReplayUsesRuntimeTLSVerification(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/tls"}}}}
	for _, policy := range []string{"verify", "opt_out", "trusted_ca"} {
		t.Run(policy, func(t *testing.T) {
			transport := NewTransport(policy == "opt_out")
			defer transport.CloseIdleConnections()
			if policy == "trusted_ca" {
				roots := x509.NewCertPool()
				roots.AddCert(target.Certificate())
				transport.TLSClientConfig.RootCAs = roots
			}
			rep := New(&http.Client{Transport: transport}, zerolog.Nop())
			results, err := rep.ReplayIsolatedSession(context.Background(), session, target.URL, time.Second, nil)
			if err != nil || len(results) != 1 {
				t.Fatal("isolated replay failed", err, len(results))
			}
			if policy == "verify" {
				var unknown x509.UnknownAuthorityError
				if !errors.As(results[0].Err, &unknown) || results[0].RequestSent {
					t.Fatal("untrusted certificate was accepted", results[0].Err)
				}
			} else if results[0].Err != nil || results[0].StatusCode != http.StatusNoContent || !results[0].RequestSent {
				t.Fatal("configured trust policy was lost", results[0].Err, results[0].StatusCode)
			}
		})
	}
	// An earlier opt-out must not weaken a later default client.
	result := New(nil, zerolog.Nop()).ReplayExchange(context.Background(), session.Entries[0], target.URL, nil)
	var unknown x509.UnknownAuthorityError
	if !errors.As(result.Err, &unknown) || calls.Load() != 2 {
		t.Fatal("TLS policy leaked between runtimes", result.Err, calls.Load())
	}
}
