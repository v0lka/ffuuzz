package store

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

func TestLeafNamedCADoesNotReplaceRoot(t *testing.T) {
	dir := t.TempDir()
	cfg := config.CertCacheConfig{CertDir: dir, MaxEntries: 5}
	cs, err := NewCertStore(cfg, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	certBefore, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	keyBefore, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := cs.GetCertFor("ca")
	if err != nil {
		t.Fatal(err)
	}
	certAfter, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	keyAfter, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(certBefore, certAfter) || !bytes.Equal(keyBefore, keyAfter) {
		t.Fatal("leaf overwrote the root CA")
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal("private CA directory permissions", err)
	}
	info, err = os.Stat(filepath.Join(dir, "ca.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("private root key permissions", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "leaf")); !os.IsNotExist(err) {
		t.Fatal("leaf key persisted", err)
	}
	reloaded, err := NewCertStore(cfg, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(reloaded.rootX)
	if _, err := x.Verify(x509.VerifyOptions{Roots: roots, DNSName: "ca"}); err != nil {
		t.Fatal(err)
	}
}

func TestCertificateHostsAreValidatedAndNormalized(t *testing.T) {
	valid := map[string]string{"CA": "ca", "Example.COM.": "example.com", "Example.COM。": "example.com", "127.0.0.1": "127.0.0.1", "2001:0db8::1": "2001:db8::1", "bücher.example": "xn--bcher-kva.example"}
	for input, want := range valid {
		got, err := normalizeCertHost(input)
		if err != nil || got != want {
			t.Fatalf("normalize %q: %q, %v", input, got, err)
		}
	}
	cs := memoryOnlyCertStore(t)
	for _, host := range []string{"", "../ca", "a/b", "a\\b", "bad host", "a\n", "https://example.com", "example.com:443", "a..b", "-a.test", "a-.test", "*.test", strings.Repeat("a", 64) + ".test"} {
		if _, err := cs.GetCertFor(host); err == nil {
			t.Fatalf("accepted invalid hostname %q", host)
		}
	}
	a, err := cs.GetCertFor("Example.COM.")
	if err != nil {
		t.Fatal(err)
	}
	b, err := cs.GetCertFor("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Certificate[0], b.Certificate[0]) {
		t.Fatal("equivalent hostnames bypassed the cache")
	}
}

func newDiskCertStore(t *testing.T, dir string) *CertStore {
	t.Helper()
	cs, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestIndependentInstallationsAndReload(t *testing.T) {
	dir := t.TempDir()
	first := newDiskCertStore(t, dir)
	other := newDiskCertStore(t, t.TempDir())
	if bytes.Equal(first.RootCAPEM(), other.RootCAPEM()) {
		t.Fatal("independent installations reused a CA")
	}
	if !bytes.Equal(first.RootCAPEM(), newDiskCertStore(t, dir).RootCAPEM()) {
		t.Fatal("restart replaced the CA")
	}
	keyPath := filepath.Join(dir, "ca.key")
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	newDiskCertStore(t, dir)
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("CA key permissions not restricted: %v", err)
	}
}

func TestConcurrentInitializationsUseOneCA(t *testing.T) {
	dir := t.TempDir()
	const count = 6
	stores := make([]*CertStore, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			stores[i], errs[i] = NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop())
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("initialization %d: %v", i, err)
		}
		if !bytes.Equal(stores[0].RootCAPEM(), stores[i].RootCAPEM()) {
			t.Fatal("parallel initializations returned different CAs")
		}
	}
	if !bytes.Equal(stores[0].RootCAPEM(), newDiskCertStore(t, dir).RootCAPEM()) {
		t.Fatal("persisted CA differs from the active CA")
	}
}

// The subprocess uses the test binary itself, with no project files or CA keys.
func TestCAProcessHelper(t *testing.T) {
	dir := os.Getenv("FFUUZZ_CA_TEST_DIR")
	if dir == "" {
		t.Skip("subprocess helper")
	}
	if os.Getenv("FFUUZZ_CA_LOCK_ONLY") == "1" {
		root, err := openPrivateCertDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lockCertRoot(root); err != nil {
			t.Fatal(err)
		}
		// Deliberately bypass cleanup to exercise OS lock release on process exit.
		os.Exit(0)
	}
	cs := newDiskCertStore(t, dir)
	fmt.Printf("ROOT=%x\n", sha256.Sum256(cs.RootCAPEM()))
}

func TestConcurrentProcessesUseOneCA(t *testing.T) {
	dir := t.TempDir()
	const count = 4
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	outputs, errs := make([][]byte, count), make([]error, count)
	for i := range count {
		wg.Go(func() {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCAProcessHelper$")
			cmd.Env = append(os.Environ(), "FFUUZZ_CA_TEST_DIR="+dir)
			outputs[i], errs[i] = cmd.CombinedOutput()
		})
	}
	wg.Wait()
	root := newDiskCertStore(t, dir)
	want := fmt.Sprintf("ROOT=%x\n", sha256.Sum256(root.RootCAPEM()))
	for i, err := range errs {
		if err != nil || !bytes.Contains(outputs[i], []byte(want)) {
			t.Fatalf("process %d: %v\n%s", i, err, outputs[i])
		}
	}
}

func TestCAInitializationLockReleasedOnExit(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCAProcessHelper$")
	cmd.Env = append(os.Environ(), "FFUUZZ_CA_TEST_DIR="+dir, "FFUUZZ_CA_LOCK_ONLY=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lock helper: %v\n%s", err, out)
	}
	newDiskCertStore(t, dir)
}

func TestSymlinksCannotRedirectCertificateStorage(t *testing.T) {
	t.Run("root directory", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		if err := os.Chmod(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "certs")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		if _, err := NewCertStore(config.CertCacheConfig{CertDir: link}, config.TLSConfig{}, zerolog.Nop()); err == nil {
			t.Fatal("symlink directory accepted")
		}
		assertOutsideUnchanged(t, outside)
	})
	for _, name := range []string{"ca.pem", "ca.key", ".ca.lock"} {
		t.Run(name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			newDiskCertStore(t, dir)
			path := filepath.Join(dir, name)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(outside, "sentinel")
			before := []byte("must not be read as a CA, changed or chmodded")
			if err := os.WriteFile(target, before, 0o644); err != nil {
				t.Fatal(err)
			}
			// Set the fixture mode independently of the process umask.
			if err := os.Chmod(target, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			if _, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop()); err == nil {
				t.Fatal("symlink file accepted")
			}
			after, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("symlink target changed: %v", err)
			}
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("symlink target permissions changed: %v", err)
			}
		})
	}
	t.Run("leaf directory", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		cs := newDiskCertStore(t, dir)
		if err := os.Chmod(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "leaf")); err != nil {
			t.Fatal(err)
		}
		if _, err := cs.GetCertFor("ca"); err != nil {
			t.Fatalf("disk failure should preserve in-memory generation: %v", err)
		}
		assertOutsideUnchanged(t, outside)
		if !bytes.Equal(cs.RootCAPEM(), newDiskCertStore(t, dir).RootCAPEM()) {
			t.Fatal("root changed after redirected leaf write")
		}
	})
}

func assertOutsideUnchanged(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside directory modified: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("outside directory permissions changed: %v", err)
	}
}

func TestOversizedRootFilesAreRejected(t *testing.T) {
	for _, name := range []string{"ca.pem", "ca.key"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			newDiskCertStore(t, dir)
			before := bytes.Repeat([]byte{'x'}, (64<<10)+1)
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop())
			if err == nil || !strings.Contains(err.Error(), "64 KiB") {
				t.Fatalf("oversized %s not rejected: %v", name, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("oversized CA was replaced: %v", err)
			}
		})
	}
}

func TestLeafValidityAndExpiredCache(t *testing.T) {
	cs := memoryOnlyCertStore(t)
	cs.rootX.NotBefore = time.Now().Add(-time.Minute).Truncate(time.Second)
	cs.rootX.NotAfter = time.Now().Add(time.Hour).Truncate(time.Second)
	cert, err := cs.GetCertFor("validity.example")
	if err != nil {
		t.Fatal(err)
	}
	if cert.Leaf.NotBefore.Before(cs.rootX.NotBefore) || cert.Leaf.NotAfter.After(cs.rootX.NotAfter) {
		t.Fatal("leaf validity exceeds CA validity")
	}
	cert.Leaf.NotAfter = time.Now().Add(-time.Minute)
	renewed, err := cs.GetCertFor("validity.example")
	if err != nil || bytes.Equal(cert.Certificate[0], renewed.Certificate[0]) {
		t.Fatalf("expired cached leaf was not renewed: %v", err)
	}
	cs.rootX.NotAfter = time.Now().Add(-time.Minute)
	for _, host := range []string{"validity.example", "new.example"} {
		if _, err := cs.GetCertFor(host); err == nil {
			t.Fatal("expired CA served a cached or new certificate")
		}
	}
}

func TestInvalidRootIsRejectedWithoutReplacement(t *testing.T) {
	cs := memoryOnlyCertStore(t)
	keyDER, err := x509.MarshalPKCS8PrivateKey(cs.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	cases := []struct {
		name string
		edit func(*x509.Certificate)
	}{
		{"leaf", func(x *x509.Certificate) {
			x.IsCA = false
			x.KeyUsage = x509.KeyUsageDigitalSignature
			x.MaxPathLen = 0
			x.MaxPathLenZero = false
		}},
		{"expired", func(x *x509.Certificate) { x.NotAfter = time.Now().Add(-time.Minute) }},
		{"future", func(x *x509.Certificate) { x.NotBefore = time.Now().Add(time.Hour) }},
		{"no_signing_usage", func(x *x509.Certificate) { x.KeyUsage = x509.KeyUsageDigitalSignature }},
		{"bad_signature", func(x *x509.Certificate) {}},
		{"not_self_issued", func(x *x509.Certificate) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := *cs.rootX
			tc.edit(&tmpl)
			parent := tmpl
			if tc.name == "not_self_issued" {
				parent.RawSubject = nil
				parent.Subject.CommonName = "another CA"
			}
			der, err := x509.CreateCertificate(rand.Reader, &tmpl, &parent, cs.rootKey.(crypto.Signer).Public(), cs.rootKey)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "bad_signature" {
				der[len(der)-1] ^= 1
			}
			certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
			dir := t.TempDir()
			certPath, keyPath := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca.key")
			if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop()); err == nil {
				t.Fatal("invalid root was accepted")
			}
			after, err := os.ReadFile(certPath)
			if err != nil || !bytes.Equal(after, certPEM) {
				t.Fatalf("invalid CA was replaced: %v", err)
			}
		})
	}
}

func TestMismatchedRootKeyIsNotReplaced(t *testing.T) {
	dir, otherDir := t.TempDir(), t.TempDir()
	newDiskCertStore(t, dir)
	newDiskCertStore(t, otherDir)
	key, err := os.ReadFile(filepath.Join(otherDir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ca.key")
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop()); err == nil {
		t.Fatal("mismatched root key accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(key, after) {
		t.Fatalf("mismatched root key replaced: %v", err)
	}
}

func TestOrphanRootKeyIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "ca.key")
	before := []byte("orphan key must remain untouched")
	if err := os.WriteFile(keyPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop())
	if err == nil {
		t.Fatal("incomplete keypair was accepted")
	}
	after, err := os.ReadFile(keyPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("orphan key was replaced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.pem")); !os.IsNotExist(err) {
		t.Fatal("new certificate was created beside an orphan key")
	}
}
