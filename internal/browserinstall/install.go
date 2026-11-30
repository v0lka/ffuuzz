// Package browserinstall resolves browser executables and verifies macOS Chrome installations.
package browserinstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

var (
	ErrNotFound              = errors.New("Chrome is not installed")
	ErrInvalid               = errors.New("Chrome installation verification failed")
	ErrUnsupported           = errors.New("Chrome installation is not supported on this platform")
	ErrPathRequired          = errors.New("FFUUZZ_CHROME_PATH must be an absolute path to a trusted Chrome/Chromium executable")
	ErrConfiguredUnavailable = errors.New("configured Chrome/Chromium executable is unavailable")
)

type Installation struct {
	Executable string
	Version    string
	Verified   bool
	bundle     string
}

// Crawler preserves explicit operator trust separately from publisher verification.
func Crawler(ctx context.Context, configured string) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	if configured != "" {
		return explicit(configured)
	}
	if runtime.GOOS == "darwin" {
		return Chrome(ctx)
	}
	// Other platforms retain their existing discovery without claiming publisher verification.
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			return explicit(path)
		}
	}
	return Installation{}, ErrNotFound
}

func explicit(path string) (Installation, error) {
	if !filepath.IsAbs(path) {
		return Installation{}, ErrPathRequired
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Installation{}, ErrConfiguredUnavailable
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		return Installation{}, ErrConfiguredUnavailable
	}
	return Installation{Executable: canonical}, nil
}

// Recheck the same selected installation, never resolve a different browser after admission.
func (i Installation) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !i.Verified {
		current, err := explicit(i.Executable)
		if err != nil {
			return err
		}
		if current.Executable != i.Executable {
			return ErrConfiguredUnavailable
		}
		return nil
	}
	current, err := findChrome(ctx, []string{i.bundle}, verifyChromeBundle)
	if err != nil {
		return err
	}
	if current.Executable != i.Executable {
		return ErrInvalid
	}
	return nil
}

func findChrome(ctx context.Context, candidates []string, verify func(context.Context, string) (Installation, error)) (Installation, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	failure := ErrNotFound
	for _, bundle := range candidates {
		if err := ctx.Err(); err != nil {
			return Installation{}, err
		}
		installation, err := verify(ctx, bundle)
		if err == nil {
			return installation, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			failure = ErrInvalid
			if errors.Is(err, ErrUnsupported) {
				failure = ErrUnsupported
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	return Installation{}, failure
}

// Verification helpers and the manual browser receive no application credentials or loader hooks.
func Environment() []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8"}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		env = append(env, "HOME="+home)
	}
	if temporary := os.TempDir(); filepath.IsAbs(temporary) {
		env = append(env, "TMPDIR="+temporary)
	}
	return env
}
