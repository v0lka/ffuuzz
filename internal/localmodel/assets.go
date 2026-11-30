package localmodel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

var ErrIntegrity = errors.New("local model asset does not match the reviewed catalog")

// Verify reads data only; the model parser never sees unknown weights.
func Verify(ctx context.Context, path string, expected Artifact, progress func(int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := openRegular(path, expected.Bytes)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return verifyFile(ctx, f, expected, progress)
}

// Hash the admitted descriptor, including downloads that are still open.
func verifyFile(ctx context.Context, f *os.File, expected Artifact, progress func(int64)) error {
	s, err := f.Stat()
	if err != nil || !s.Mode().IsRegular() || s.Size() != expected.Bytes {
		return ErrIntegrity
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	buffer := make([]byte, 1<<20)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := f.Read(buffer)
		if n > 0 {
			if int64(n) > expected.Bytes-total {
				return ErrIntegrity
			}
			_, _ = h.Write(buffer[:n])
			total += int64(n)
			if progress != nil {
				progress(total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if total != expected.Bytes || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return ErrIntegrity
	}
	return nil
}

// Cancellable downloads retain partial data; every completed artifact is hashed.
// Only catalog URLs reach this private method. No user-controlled download URL.
func download(ctx context.Context, destination string, asset Artifact, progress func(int64)) error {
	if Verify(ctx, destination, asset, nil) == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	partial := destination + ".partial"
	f, err := openPartialFile(partial, asset.Bytes)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	s, err := f.Stat()
	if err != nil {
		return err
	}
	offset := s.Size()
	if offset > asset.Bytes {
		return ErrIntegrity
	}
	if offset < asset.Bytes {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
		if err != nil {
			return err
		}
		if offset > 0 {
			request.Header.Set("Range", "bytes="+itoa(offset)+"-")
		}
		client := &http.Client{Transport: &http.Transport{Proxy: nil, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 8 || req.URL.Scheme != "https" {
				return errors.New("invalid asset redirect")
			}
			return nil
		}}
		defer client.CloseIdleConnections()
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode == http.StatusOK {
			offset = 0
			if err := f.Truncate(0); err != nil {
				return err
			}
		} else if response.StatusCode != http.StatusPartialContent || offset == 0 || !strings.HasPrefix(response.Header.Get("Content-Range"), "bytes "+itoa(offset)+"-") {
			return errors.New("asset download failed")
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		buffer := make([]byte, 1<<20)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, readErr := response.Body.Read(buffer)
			if n > 0 {
				offset += int64(n)
				if offset > asset.Bytes {
					return ErrIntegrity
				}
				if _, err := f.Write(buffer[:n]); err != nil {
					return err
				}
				if progress != nil {
					progress(offset)
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := verifyFile(ctx, f, asset, nil); err != nil {
		if errors.Is(err, ErrIntegrity) {
			_ = os.Remove(partial)
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Capture the path before checking identity; staging renames never copy weights.
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	staged := filepath.Join(stage, "asset")
	if err := os.Rename(partial, staged); err != nil {
		return err
	}
	named, err := os.Lstat(staged)
	opened, statErr := f.Stat()
	if err != nil || statErr != nil || !named.Mode().IsRegular() || !os.SameFile(named, opened) {
		return ErrIntegrity
	}
	if err := os.Rename(staged, destination); err != nil {
		// A failed publication keeps the verified bytes available for another attempt.
		_ = os.Rename(staged, partial)
		return err
	}
	return nil
}

// The archive digest is checked before extraction. Paths and links stay inside
// a fresh private staging directory; devices and hard links are rejected.
func extractRuntime(ctx context.Context, archive, destination string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	reader := tar.NewReader(gz)
	var size int64
	entries := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > 4096 {
			return ErrIntegrity
		}
		name := filepath.Clean(h.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return ErrIntegrity
		}
		path := filepath.Join(destination, name)
		// Reject parent symlinks before MkdirAll can follow them. Runtime links
		// are files only; no archive entry can turn a directory into an alias.
		parent := filepath.Dir(path)
		for current := parent; current != destination; current = filepath.Dir(current) {
			if !within(destination, current) {
				return ErrIntegrity
			}
			if info, err := os.Lstat(current); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return ErrIntegrity
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			size += h.Size
			if h.Size < 0 || size > 512<<20 {
				return ErrIntegrity
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			mode := os.FileMode(0600)
			if h.Mode&0111 != 0 {
				mode = 0700
			}
			out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, err = io.CopyN(out, reader, h.Size)
			closeErr := out.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			target := filepath.Clean(filepath.Join(filepath.Dir(path), h.Linkname))
			if filepath.IsAbs(h.Linkname) || !within(destination, target) {
				return ErrIntegrity
			}
			if err := os.Symlink(h.Linkname, path); err != nil {
				return err
			}
		default:
			return ErrIntegrity
		}
	}
	return nil
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".publish-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(data); err != nil {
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
	return os.Rename(f.Name(), path)
}
