// Package artifactio reads untrusted evidence files inside one filesystem root.
package artifactio

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const MaxBytes = 16 << 20

// Read rejects traversal, escaping symlinks, special files and oversized input.
// Context checks surround bounded local I/O; no orphaned reader goroutine remains
// after cancellation. Opening a FIFO is nonblocking on Unix.
func Read(ctx context.Context, dir, relative string) ([]byte, error) {
	return ReadLimit(ctx, dir, relative, MaxBytes)
}

// ReadLimit applies a tighter bound before allocation, including forged receipts.
func ReadLimit(ctx context.Context, dir, relative string, limit int64) ([]byte, error) {
	if limit <= 0 || limit > MaxBytes {
		return nil, errors.New("invalid artifact read limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsLocal(relative) {
		return nil, errors.New("invalid artifact path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("artifact root unavailable")
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(relative, os.O_RDONLY|nonblock, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, errors.New("artifact unavailable")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("unsupported artifact file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("artifact read failed or exceeds limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}
