package settings

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/config"
)

func TestSaveListenerTLSPrecedenceAndAtomicRejection(t *testing.T) {
	for _, tc := range []struct {
		name            string
		filePair        bool
		environment     string
		flags           string
		removeSavedPair bool
		address         string
		wantValid       bool
	}{
		{name: "network requires TLS"},
		{name: "saved pair", filePair: true, wantValid: true},
		{name: "environment pair", environment: "pair", wantValid: true},
		{name: "empty environment masks saved pair", filePair: true, environment: "empty"},
		{name: "flags override empty environment", environment: "empty", flags: "pair", wantValid: true},
		{name: "empty flags override saved pair", filePair: true, flags: "empty"},
		{name: "removed saved pair is not inherited process environment", filePair: true, removeSavedPair: true},
		{name: "loopback HTTP remains valid", address: "127.0.0.1:9091", wantValid: true},
		{name: "loopback rejects unpaired TLS", environment: "certificate", address: "127.0.0.1:9091"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// LoadFile publishes dotenv values into the process. Register all keys
			// before loading so one case cannot affect another or the wider suite.
			keys := []string{"FFUUZZ_API_TOKEN", "FFUUZZ_API_TLS_CERT", "FFUUZZ_API_TLS_KEY", "FFUUZZ_API_ORIGINS", "FFUUZZ_PROXY_TOKEN"}
			for _, key := range config.SettingFields() {
				keys = append(keys, key)
			}
			for _, key := range keys {
				t.Setenv(key, "")
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			certPath, keyPath := listenerCertificate(t, dir)
			original := "# preserve unrelated settings\nFFUUZZ_API_ADDRESS=127.0.0.1:8081\nFFUUZZ_API_TOKEN=" + strings.Repeat("fixture-", 5) + "\n"
			if tc.filePair {
				original += fmt.Sprintf("FFUUZZ_API_TLS_CERT=%q\nFFUUZZ_API_TLS_KEY=%q\n", certPath, keyPath)
			}
			path := filepath.Join(dir, ".env")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			switch tc.environment {
			case "pair":
				t.Setenv("FFUUZZ_API_TLS_CERT", certPath)
				t.Setenv("FFUUZZ_API_TLS_KEY", keyPath)
			case "empty":
				t.Setenv("FFUUZZ_API_TLS_CERT", "")
				t.Setenv("FFUUZZ_API_TLS_KEY", "")
			case "certificate":
				t.Setenv("FFUUZZ_API_TLS_CERT", certPath)
			}
			var flags []string
			if tc.flags == "pair" {
				flags = []string{"-api-tls-cert", certPath, "-api-tls-key", keyPath}
			} else if tc.flags == "empty" {
				flags = []string{"-api-tls-cert=", "-api-tls-key="}
			}
			active, err := config.LoadFile(flags, path)
			if err != nil {
				t.Fatal(err)
			}
			service := New(path, active)
			if tc.removeSavedPair {
				original = strings.Split(original, "FFUUZZ_API_TLS_CERT=")[0]
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			view, err := service.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			address := tc.address
			if address == "" {
				address = "0.0.0.0:8081"
			}
			err = service.Save(context.Background(), Update{ExpectedRevision: &view.Revision, APIAddress: &address})
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !tc.wantValid {
				var validation *ValidationError
				if !errors.As(err, &validation) || len(validation.Fields) == 0 || validation.Fields[0].Field != "api_address" {
					t.Fatalf("expected field validation failure, got %v", err)
				}
				if string(data) != original {
					t.Fatal("rejected save changed the file")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), address) || !strings.Contains(string(data), "# preserve unrelated settings") {
				t.Fatal("save lost the requested address or unrelated content")
			}
			if active.APIAddress != "127.0.0.1:8081" {
				t.Fatal("save changed the active configuration")
			}
		})
	}
}

func listenerCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, "api.pem"), filepath.Join(dir, "api.key")
	for path, block := range map[string]*pem.Block{certPath: {Type: "CERTIFICATE", Bytes: der}, keyPath: {Type: "PRIVATE KEY", Bytes: encodedKey}} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := config.LoadAPITLS("0.0.0.0:8081", certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestSaveRespectsRuntimeManagedListenerWithoutRelaxingNetworkTLS(t *testing.T) {
	for _, tc := range []struct {
		name      string
		managed   bool
		address   string
		wantValid bool
	}{
		{"managed loopback ignores external TLS", true, "127.0.0.1:45001", true},
		{"ordinary file still requires TLS", false, "127.0.0.1:45001", false},
		{"managed network still requires TLS", true, "0.0.0.0:45001", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FFUUZZ_API_TLS_CERT", "synthetic-external-certificate-must-not-be-read")
			t.Setenv("FFUUZZ_API_TLS_KEY", "")
			token := strings.Repeat("fixture-", 5)
			t.Setenv("FFUUZZ_API_TOKEN", token)
			path := filepath.Join(t.TempDir(), ".env")
			initial := "FFUUZZ_API_ADDRESS=0.0.0.0:8081\nFFUUZZ_API_TOKEN=" + token + "\n"
			if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			active := config.DefaultConfig()
			active.APIAddress, active.APIToken = tc.address, token
			if tc.managed {
				active.SettingOrigins = map[string]config.SettingOrigin{"api_address": {Source: config.SettingRuntime}}
			}
			service := New(path, active)
			if tc.managed && tc.wantValid {
				// The service retains its startup policy even if the caller changes its source metadata.
				active.SettingOrigins["api_address"] = config.SettingOrigin{Source: config.SettingFlag}
			}
			workers := 16
			err := service.Save(context.Background(), Update{Workers: &workers})
			if (err == nil) != tc.wantValid {
				t.Fatalf("save valid=%v, error=%v", tc.wantValid, err)
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantValid {
				if !strings.Contains(string(data), initial) || !strings.Contains(string(data), "FFUUZZ_WORKERS=16") {
					t.Fatal("save changed managed saved values or lost the requested update")
				}
			} else if string(data) != initial {
				t.Fatal("rejected save modified the file")
			}
		})
	}
}
