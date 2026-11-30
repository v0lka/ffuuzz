package artifactio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func Digest(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }

func publicationDirectory(relative string, data []byte) (string, error) {
	if !filepath.IsLocal(relative) || len(data) > MaxBytes {
		return "", errors.New("invalid artifact size or path")
	}
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) != 2 || parts[0] == "." || parts[1] == "." {
		return "", errors.New("invalid artifact location")
	}
	return parts[0], nil
}

// Write publishes a private file with an exclusive random temporary name.
// Root confines filesystem resolution; fsync precedes rename and receipt READY.
func Write(ctx context.Context, dir, relative string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	campaign, err := publicationDirectory(relative, data)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := writeAndRename(ctx, root, campaign, relative, data); err != nil {
		return err
	}
	if err := syncPublicationDirectory(root, campaign); err != nil {
		return err
	}
	// Persist the campaign directory's entry in the artifact root as well.
	if err := syncPublicationDirectory(root, "."); err != nil {
		return err
	}
	_, err = removeLegacyTemporary(root, relative)
	return err
}

// Both single and grouped publication use the same confined staging path.
// A successful return means rename completed, but directory sync is still due.
func writeAndRename(ctx context.Context, root *os.Root, campaign, relative string, data []byte) error {
	if err := root.Mkdir(campaign, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := root.Lstat(campaign)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid artifact directory")
	}
	if err := root.Chmod(campaign, 0700); err != nil {
		return err
	}
	tmp := filepath.Join(campaign, ".publish-"+uuid.NewString())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = root.Remove(tmp) }()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, relative)
}

func syncPublicationDirectory(root *os.Root, name string) error {
	d, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

func removeLegacyTemporary(root *os.Root, relative string) (os.FileInfo, error) {
	// Remove a legacy fixed staging name only after publishing its replacement.
	name := relative + ".tmp"
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := root.Remove(name); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return info, nil
}

func ReadVerified(ctx context.Context, dir, relative string, size int64, digest string) ([]byte, error) {
	return ReadVerifiedLimit(ctx, dir, relative, size, digest, MaxBytes)
}

// ReadVerifiedLimit keeps integrity checks and the caller's allocation bound.
func ReadVerifiedLimit(ctx context.Context, dir, relative string, size int64, digest string, limit int64) ([]byte, error) {
	// A digest-bearing receipt also caps physical reads; legacy digest-free reads
	// retain their existing caller bound. ReadLimit permits one sentinel byte.
	if digest != "" && size > 0 {
		limit = min(limit, size)
	}
	b, err := ReadLimit(ctx, dir, relative, limit)
	if err != nil {
		return nil, err
	}
	if digest != "" && (int64(len(b)) != size || Digest(b) != digest) {
		return nil, errors.New("artifact integrity check failed")
	}
	return b, nil
}
