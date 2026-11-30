package store

import (
	"crypto/x509"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

func TestCrawlerCATrustsIPLeafWithoutDisablingVerification(t *testing.T) {
	cs, err := NewCertStore(config.CertCacheConfig{MemoryOnly: true}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cs.RootCAPEM()) {
		t.Fatal("missing public CA")
	}
	for _, host := range []string{"127.0.0.1", "::1", "example.test"} {
		leaf, err := cs.GetCertFor(host)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(leaf.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: host}); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
}
