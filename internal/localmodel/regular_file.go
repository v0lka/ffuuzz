package localmodel

import (
	"bytes"
	"context"
	"io"
	"os"
)

// Check both the path and opened descriptor: a special file must never be read,
// including when a regular path was replaced between Stat and Open. On Unix the
// open itself is nonblocking, so replacement with a FIFO cannot stall admission.
func openRegular(path string, maxBytes int64) (*os.File, error) {
	before, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() < 0 || before.Size() > maxBytes {
		return nil, ErrIntegrity
	}
	f, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || after.Size() < 0 || after.Size() > maxBytes || !os.SameFile(before, after) {
		_ = f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}

// The extra byte detects growth after the size check. No unbounded read or
// io.Copy fast path can bypass the context/byte limit between read chunks.
func copyBounded(ctx context.Context, dst io.Writer, src io.Reader, maxBytes int64) (int64, error) {
	if maxBytes < 0 {
		return 0, ErrIntegrity
	}
	buffer := make([]byte, 64<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		limit := min(int64(len(buffer)), maxBytes-total+1)
		n, readErr := src.Read(buffer[:int(limit)])
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if int64(n) > maxBytes-total {
			return total, ErrIntegrity
		}
		if n > 0 {
			written, err := dst.Write(buffer[:n])
			total += int64(written)
			if err != nil {
				return total, err
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
		if n == 0 {
			return total, io.ErrNoProgress
		}
	}
}

func readRegular(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := openRegular(path, maxBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var data bytes.Buffer
	if _, err := copyBounded(ctx, &data, f, maxBytes); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}
