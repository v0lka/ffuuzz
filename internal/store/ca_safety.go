package store

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// Normalize before using a host in the cache, certificate or filename.
func normalizeCertHost(host string) (string, error) {
	if host == "" || len(host) > 1024 {
		return "", errors.New("invalid certificate hostname")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	host, err := idna.Lookup.ToASCII(host)
	host = strings.TrimSuffix(host, ".")
	if err != nil || host == "" || len(host) > 253 {
		return "", errors.New("invalid certificate hostname")
	}
	host = strings.ToLower(host)
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("invalid certificate hostname")
		}
		for _, ch := range label {
			if ch != '-' && (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
				return "", errors.New("invalid certificate hostname")
			}
		}
	}
	return host, nil
}

// Keep an open directory handle: later reads and writes cannot escape through
// a replaced path or symlink. The configured directory itself must be real.
func openPrivateCertDir(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("certificate directory must be a real directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if err := checkPrivateDir(root, info); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func checkPrivateDir(root *os.Root, before os.FileInfo) error {
	after, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !before.IsDir() || !os.SameFile(before, after) {
		return errors.New("certificate directory changed while opening")
	}
	return root.Chmod(".", 0o700)
}

// Reject non-regular files before opening and verify the opened inode too.
// Nonblocking/no-follow flags prevent a FIFO or symlink substitution on Unix.
func openRegularCertFile(root *os.Root, name string, flags int) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil && (!errors.Is(err, os.ErrNotExist) || flags&os.O_CREATE == 0) {
		return nil, err
	}
	if before != nil && !before.Mode().IsRegular() {
		return nil, errors.New("certificate files must be regular files, not symlinks")
	}
	f, err := root.OpenFile(name, flags|certFileOpenFlags, 0o600)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || before != nil && !os.SameFile(before, after) {
		_ = f.Close()
		return nil, errors.New("certificate file changed while opening")
	}
	return f, nil
}

func readCAFile(root *os.Root, name string, private bool) ([]byte, error) {
	f, err := openRegularCertFile(root, name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("CA file exceeds 64 KiB")
	}
	if private {
		if err := f.Chmod(0o600); err != nil {
			return nil, fmt.Errorf("restrict CA key permissions: %w", err)
		}
	}
	return data, nil
}

// The persistent lock file must never be removed: unlinking it would let two
// processes lock different inodes. Closing the handle releases the OS lock,
// including after a crash. Waits are bounded so startup cannot hang forever.
func lockCertRoot(root *os.Root) (*os.File, error) {
	// Separate exclusive creation from opening an existing file. Concurrent
	// create-or-open through os.Root can return a spurious ENOENT on macOS
	// (golang/go#81246); neither of these two operations has that race.
	f, err := openRegularCertFile(root, ".ca.lock", os.O_RDWR|os.O_CREATE|os.O_EXCL)
	if errors.Is(err, os.ErrExist) {
		f, err = openRegularCertFile(root, ".ca.lock", os.O_RDWR)
	}
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		locked, err := tryCertLock(f)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if locked {
			return f, nil
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, errors.New("timed out waiting for CA initialization lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Publish complete files from the same directory. A new CA uses a hard link
// rather than replacement, so even an unexpected competing writer cannot
// overwrite an existing root. A crash between the two files fails closed on
// restart; an incomplete CA is never silently replaced.
func writeCertFile(root *os.Root, name string, data []byte, perm os.FileMode, replace bool) error {
	tmpName := ".tmp-" + rand.Text()
	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmpName) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if replace {
		return root.Rename(tmpName, name)
	}
	return root.Link(tmpName, name)
}

func validateSigningCA(cert *x509.Certificate) error {
	if !cert.BasicConstraintsValid || !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return errors.New("loaded certificate is not a signing CA")
	}
	if !certificateCurrent(cert) {
		return errors.New("CA certificate is outside its validity period")
	}
	if !bytes.Equal(cert.RawIssuer, cert.RawSubject) {
		return errors.New("root CA must be self-issued")
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return fmt.Errorf("invalid root CA signature: %w", err)
	}
	return nil
}

func certificateCurrent(cert *x509.Certificate) bool {
	now := time.Now()
	return cert != nil && !now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}
