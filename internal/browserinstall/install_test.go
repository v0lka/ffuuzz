package browserinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testExecutable(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func TestExplicitBrowserNeverUsesPATHOrClaimsPublisherVerification(t *testing.T) {
	path := testExecutable(t, "custom-chrome")
	t.Setenv("PATH", filepath.Dir(path))
	if _, err := Crawler(context.Background(), "custom-chrome"); !errors.Is(err, ErrPathRequired) {
		t.Fatal("relative browser path was accepted", err)
	}
	installation, err := Crawler(context.Background(), path)
	if err != nil || installation.Executable != path || installation.Verified || installation.Version != "" {
		t.Fatal("operator trust was mistaken for publisher verification", installation, err)
	}
	if err := installation.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := installation.Check(context.Background()); !errors.Is(err, ErrConfiguredUnavailable) {
		t.Fatal("removed browser remained usable", err)
	}
	for _, invalid := range []string{filepath.Dir(path), path} {
		if _, err := Crawler(context.Background(), invalid); !errors.Is(err, ErrConfiguredUnavailable) || strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Fatal("invalid browser or private path reached the caller", err)
		}
	}
}

func TestExplicitBrowserPinsTheResolvedExecutable(t *testing.T) {
	first, second := testExecutable(t, "first"), testExecutable(t, "second")
	link := filepath.Join(t.TempDir(), "selected")
	if err := os.Symlink(first, link); err != nil {
		t.Skip("symlinks unavailable", err)
	}
	installation, err := Crawler(context.Background(), link)
	if err != nil || installation.Executable != first {
		t.Fatal(installation, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	if err := installation.Check(context.Background()); err != nil || installation.Executable != first {
		t.Fatal("changed selector switched the accepted executable", installation, err)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, first); err != nil {
		t.Fatal(err)
	}
	if err := installation.Check(context.Background()); !errors.Is(err, ErrConfiguredUnavailable) {
		t.Fatal("recheck followed a replaced executable", err)
	}
}

func TestChromeDiscoveryKeepsVerificationFailuresClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		want    error
	}{
		{"missing", os.ErrNotExist, ErrNotFound},
		{"invalid", errors.New("PRIVATE_FILESYSTEM_DETAIL"), ErrInvalid},
		{"unsupported", ErrUnsupported, ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks := 0
			installation, err := findChrome(context.Background(), []string{"system-bundle", "user-bundle"}, func(context.Context, string) (Installation, error) {
				checks++
				return Installation{Executable: "PRIVATE_EXECUTABLE", Version: "PRIVATE_VERSION"}, tc.failure
			})
			if !errors.Is(err, tc.want) || checks != 2 || installation != (Installation{}) || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal(installation, err, checks)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := findChrome(ctx, []string{"only-bundle"}, func(context.Context, string) (Installation, error) { cancel(); return Installation{}, ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("verification cancellation was hidden", err)
	}
}

func TestMacAutomaticDiscoveryDoesNotTrustPATH(t *testing.T) {
	shadow := testExecutable(t, "google-chrome")
	t.Setenv("PATH", filepath.Dir(shadow))
	installation, err := Crawler(context.Background(), "")
	if runtime.GOOS == "darwin" {
		if err == nil && (!installation.Verified || installation.Executable == shadow) {
			t.Fatal("macOS fell back to an unverified PATH executable", installation)
		}
	} else if err != nil || installation.Executable != shadow || installation.Verified {
		t.Fatal("legacy discovery on other platforms changed", installation, err)
	}
}

func TestExplicitBrowserChecksCancellationAndExecutableMode(t *testing.T) {
	path := testExecutable(t, "custom")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Crawler(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Crawler(context.Background(), path); !errors.Is(err, ErrConfiguredUnavailable) {
		t.Fatal("non-executable browser accepted", err)
	}
}
