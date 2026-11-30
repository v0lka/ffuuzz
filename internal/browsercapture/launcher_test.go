package browsercapture

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/browserinstall"
)

func TestChromeAvailabilityAndRecheck(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		supported  bool
		failure    error
	}{
		{"platform", "CHROME_UNSUPPORTED", false, nil},
		{"missing", "CHROME_NOT_FOUND", true, browserinstall.ErrNotFound},
		{"invalid", "CHROME_INVALID", true, errors.New("private filesystem details")},
		{"incompatible", "CHROME_UNSUPPORTED", true, browserinstall.ErrUnsupported},
		{"available", "AVAILABLE", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked := 0
			launcher := &chromeLauncher{discover: func(context.Context) (browserinstall.Installation, error) {
				if !tc.supported {
					return browserinstall.Installation{}, browserinstall.ErrUnsupported
				}
				checked++
				return browserinstall.Installation{Version: "150.0.1.2"}, tc.failure
			}}
			availability := launcher.Check(context.Background())
			if availability.Code != tc.code || availability.Available != (tc.code == "AVAILABLE") {
				t.Fatal(availability)
			}
			if tc.code != "AVAILABLE" && availability.Version != "" {
				t.Fatal("invalid installation leaked metadata")
			}
			if tc.supported && checked != 1 {
				t.Fatal("verification skipped")
			}
			if !tc.supported && checked != 0 {
				t.Fatal("unsupported platform inspected installations")
			}
		})
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return
	}
	checked, started := 0, 0
	launcher := &chromeLauncher{discover: func(context.Context) (browserinstall.Installation, error) {
		checked++
		if checked > 1 {
			return browserinstall.Installation{}, errors.New("changed bundle")
		}
		return browserinstall.Installation{Executable: "verified"}, nil
	}, start: func(string, []string, []string, string) (Process, error) { started++; return nil, nil }}
	if !launcher.Check(context.Background()).Available {
		t.Fatal("fake availability")
	}
	_, err := launcher.Start(context.Background(), testChromeOptions(t))
	if err == nil || started != 0 || checked != 2 {
		t.Fatal("launch reused previous verification", err, started, checked)
	}
}

func testChromeOptions(t *testing.T) LaunchOptions {
	t.Helper()
	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	return LaunchOptions{ProfileDir: profile, ProxyURL: "http://127.0.0.1:23456", TargetURL: "https://example.test/api/a%2Fb?q=value", SPKI: []string{base64.StdEncoding.EncodeToString(make([]byte, 32))}}
}

func TestChromeArgumentsAndEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("supported platform only")
	}
	options := testChromeOptions(t)
	args, profile, err := chromeArguments(options)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(options.ProfileDir)
	if err != nil {
		t.Fatal(err)
	}
	if profile != canonical || !slices.Contains(args, "--user-data-dir="+canonical) {
		t.Fatal("not private canonical profile", args)
	}
	for _, required := range []string{"--proxy-server=" + options.ProxyURL, "--proxy-bypass-list=<-loopback>", "--disable-quic", "--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--ignore-certificate-errors-spki-list=" + options.SPKI[0], "--new-window", options.TargetURL} {
		if !slices.Contains(args, required) {
			t.Fatal("missing routing argument", required)
		}
	}
	for _, arg := range args {
		for _, forbidden := range []string{"headless", "remote-debugging", "no-sandbox", "disable-web-security", "ignore-certificate-errors=", "password-store", "use-mock-keychain", "disable-site-isolation", "DIRECT"} {
			if strings.Contains(arg, forbidden) {
				t.Fatal("unsafe browser argument", arg)
			}
		}
	}
	for _, key := range []string{"FFUUZZ_API_TOKEN", "DATABASE_URL", "OPENAI_API_KEY", "HTTP_PROXY", "HTTPS_PROXY", "DYLD_INSERT_LIBRARIES", "SSLKEYLOGFILE", "SSH_AUTH_SOCK", "CFFIXED_USER_HOME"} {
		t.Setenv(key, "TEST_SECRET_DO_NOT_INHERIT")
	}
	for _, entry := range browserinstall.Environment() {
		if strings.Contains(entry, "TEST_SECRET_DO_NOT_INHERIT") {
			t.Fatal("inherited secret")
		}
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains([]string{"HOME", "TMPDIR", "PATH", "LANG"}, key) {
			t.Fatal("unexpected environment", key)
		}
	}
}

func TestChromeRejectsUnsafeLaunchOptions(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("supported platform only")
	}
	for _, change := range []func(*LaunchOptions){
		func(o *LaunchOptions) { o.ProxyURL = "http://localhost:23456" },
		func(o *LaunchOptions) { o.ProxyURL = "http://127.0.0.1:23456;direct://" },
		func(o *LaunchOptions) { o.ProxyURL = "http://127.0.0.1:0" },
		func(o *LaunchOptions) { o.ProxyURL = "http://user:secret@127.0.0.1:23456" },
		func(o *LaunchOptions) { o.ProxyURL = "https://127.0.0.1:23456" },
		func(o *LaunchOptions) { o.ProxyURL = "http://127.0.0.1:23456/path" },
		func(o *LaunchOptions) { o.TargetURL = "file:///etc/passwd" },
		func(o *LaunchOptions) { o.TargetURL = "https://user:secret@example.test/" },
		func(o *LaunchOptions) { o.SPKI = []string{"arbitrary,hash"} },
		func(o *LaunchOptions) { o.ProfileDir = "relative" },
	} {
		options := testChromeOptions(t)
		change(&options)
		if _, _, err := chromeArguments(options); err == nil {
			t.Fatal("unsafe options accepted", options)
		}
	}
	options := testChromeOptions(t)
	if err := os.Chmod(options.ProfileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := chromeArguments(options); err == nil {
		t.Fatal("public profile accepted")
	}
	options = testChromeOptions(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(options.ProfileDir, link); err != nil {
		t.Fatal(err)
	}
	options.ProfileDir = link
	if _, _, err := chromeArguments(options); err == nil {
		t.Fatal("symlink profile accepted")
	}
}

func TestChromeHTTPOnlyNeedsNoCertificateException(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("supported platform only")
	}
	options := testChromeOptions(t)
	options.TargetURL, options.SPKI = "http://example.test/", nil
	args, _, err := chromeArguments(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		if strings.Contains(arg, "ignore-certificate") || strings.Contains(arg, "allow-insecure") {
			t.Fatal("HTTP-only capture added a trust exception", arg)
		}
	}
}
