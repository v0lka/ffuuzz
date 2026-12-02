//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package store

import (
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
	"golang.org/x/sys/unix"
)

func TestCertificateFIFOsAreRejected(t *testing.T) {
	for _, name := range []string{"ca.pem", "ca.key", ".ca.lock"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			newDiskCertStore(t, dir)
			path := filepath.Join(dir, name)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := NewCertStore(config.CertCacheConfig{CertDir: dir}, config.TLSConfig{}, zerolog.Nop()); err == nil {
				t.Fatal("FIFO accepted as a CA or lock file")
			}
		})
	}
}
