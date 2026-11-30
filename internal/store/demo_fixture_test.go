package store

import (
	"bytes"
	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
	"os"
	"testing"
)

func TestFreshInstallUsesIndividualCARatherThanDemoFixture(t *testing.T) {
	demo, err := os.ReadFile("testdata/demo-ca/ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	firstDir := t.TempDir()
	makeStore := func(dir string) *CertStore {
		t.Helper()
		s, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first, second, restarted := makeStore(firstDir), makeStore(t.TempDir()), makeStore(firstDir)
	if bytes.Equal(first.RootCAPEM(), demo) || bytes.Equal(first.RootCAPEM(), second.RootCAPEM()) {
		t.Fatal("shared CA reused")
	}
	if !bytes.Equal(first.RootCAPEM(), restarted.RootCAPEM()) {
		t.Fatal("restart replaced installation CA")
	}
}
