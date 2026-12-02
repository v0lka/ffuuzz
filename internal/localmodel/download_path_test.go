//go:build darwin || linux

package localmodel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// A private cache can still contain a stale or locally substituted partial path.
func TestDownloadRejectsUnsafePartialWithoutChangingOtherFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "dangling-symlink", "hardlink", "directory", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			outside := filepath.Join(t.TempDir(), "unrelated")
			original := []byte("unrelated file contents")
			if kind != "dangling-symlink" {
				if err := os.WriteFile(outside, original, 0600); err != nil {
					t.Fatal(err)
				}
			}
			destination := filepath.Join(t.TempDir(), "model")
			partial := destination + ".partial"
			var err error
			switch kind {
			case "symlink", "dangling-symlink":
				err = os.Symlink(outside, partial)
			case "hardlink":
				err = os.Link(outside, partial)
			case "directory":
				err = os.Mkdir(partial, 0700)
			case "fifo":
				err = syscall.Mkfifo(partial, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int64
			data := []byte("reviewed downloadable fixture")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, _ = w.Write(data)
			}))
			defer server.Close()
			expected := asset(data)
			expected.URL = server.URL
			if err := download(context.Background(), destination, expected, nil); !errors.Is(err, ErrIntegrity) {
				t.Fatalf("unsafe partial admitted: %v", err)
			}
			if requests.Load() != 0 {
				t.Fatal("unsafe partial started a download")
			}
			actual, err := os.ReadFile(outside)
			if kind == "dangling-symlink" {
				if !os.IsNotExist(err) {
					t.Fatal("download created the symlink target", err)
				}
			} else if err != nil || !bytes.Equal(actual, original) {
				t.Fatal("download changed an unrelated file", err)
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatal("unsafe partial was published", err)
			}
		})
	}
}

// A substituted path with the correct digest must not replace the opened file.
func TestDownloadRejectsPartialReplacementBeforePublication(t *testing.T) {
	for _, kind := range []string{"symlink", "regular-file"} {
		t.Run(kind, func(t *testing.T) {
			data := []byte("reviewed downloadable fixture")
			outside := filepath.Join(t.TempDir(), "unrelated")
			if err := os.WriteFile(outside, data, 0600); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
			defer server.Close()
			expected := asset(data)
			expected.URL = server.URL
			destination := filepath.Join(t.TempDir(), "model")
			replaced := false
			err := download(context.Background(), destination, expected, func(int64) {
				if replaced {
					return
				}
				replaced = true
				if err := os.Remove(destination + ".partial"); err != nil {
					t.Fatal(err)
				}
				var err error
				if kind == "symlink" {
					err = os.Symlink(outside, destination+".partial")
				} else {
					err = os.WriteFile(destination+".partial", data, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			if !replaced || !errors.Is(err, ErrIntegrity) {
				t.Fatal("substituted partial accepted", replaced, err)
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatal("substituted partial published", err)
			}
			actual, err := os.ReadFile(outside)
			if err != nil || !bytes.Equal(actual, data) {
				t.Fatal("publication changed an unrelated file", err)
			}
		})
	}
}

// Cancellation keeps the real partial bytes for a later explicit range request.
func TestDownloadCancellationRetainsResumableRegularFile(t *testing.T) {
	data := bytes.Repeat([]byte("reviewed fixture "), 8192)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = w.Write(data[:4096])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		offset, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"))
		if err != nil || offset <= 0 || offset >= len(data) {
			t.Error("missing retained range", r.Header.Get("Range"))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[offset:])
	}))
	defer server.Close()
	expected := asset(data)
	expected.URL = server.URL
	destination := filepath.Join(t.TempDir(), "model")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := download(ctx, destination, expected, func(int64) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatal("download ignored cancellation", err)
	}
	partial, err := os.Lstat(destination + ".partial")
	if err != nil || !partial.Mode().IsRegular() || partial.Size() <= 0 || partial.Size() >= int64(len(data)) {
		t.Fatal("cancelled download did not retain a partial regular file", partial, err)
	}
	if err := download(context.Background(), destination, expected, nil); err != nil {
		t.Fatal("resume failed", err)
	}
	info, err := os.Lstat(destination)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("resume did not publish a regular file", info, err)
	}
	if err := Verify(context.Background(), destination, expected, nil); err != nil {
		t.Fatal("resumed bytes changed", err)
	}
	if err := download(context.Background(), destination, expected, nil); err != nil || requests.Load() != 2 {
		t.Fatal("verified file was downloaded again", requests.Load(), err)
	}
	if _, err := os.Lstat(destination + ".partial"); !os.IsNotExist(err) {
		t.Fatal("successful publication retained the partial path", err)
	}
}
