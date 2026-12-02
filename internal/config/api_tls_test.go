package config

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAPITLSRequiresPairForNetworkAndKeepsLocalHTTP(t *testing.T) {
	for _, address := range []string{"0.0.0.0:8081", ":8081", "[::]:8081", "app.example:8081"} {
		if _, err := LoadAPITLS(address, "", ""); err == nil {
			t.Fatal("plaintext network API allowed", address)
		}
	}
	if cfg, err := LoadAPITLS("127.0.0.1:8081", "", ""); err != nil || cfg != nil {
		t.Fatal(cfg, err)
	}
	if _, err := LoadAPITLS("127.0.0.1:8081", "certificate", ""); err == nil {
		t.Fatal("unpaired certificate")
	}
	if _, err := LoadAPITLS("127.0.0.1:8081", "missing", "missing"); err == nil {
		t.Fatal("invalid pair")
	}
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	pair := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadAPITLS("0.0.0.0:8081", certPath, keyPath)
	if err != nil || cfg.MinVersion != tls.VersionTLS12 || len(cfg.Certificates) != 1 {
		t.Fatal(cfg, err)
	}
}
