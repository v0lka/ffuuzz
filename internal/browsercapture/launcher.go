package browsercapture

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ffuuzz/internal/browserinstall"
	"ffuuzz/internal/model"
)

type chromeLauncher struct {
	discover func(context.Context) (browserinstall.Installation, error)
	start    func(string, []string, []string, string) (Process, error)
}

// NewChromeLauncher uses an installed, publisher-verified Google Chrome only.
// Availability checks never execute the browser or install any software.
func NewChromeLauncher() Launcher { return newPlatformChromeLauncher() }

func (l *chromeLauncher) find(ctx context.Context) (browserinstall.Installation, string) {
	installation, err := l.discover(ctx)
	if err == nil {
		return installation, "AVAILABLE"
	}
	code := "CHROME_INVALID"
	if errors.Is(err, browserinstall.ErrNotFound) {
		code = "CHROME_NOT_FOUND"
	}
	if errors.Is(err, browserinstall.ErrUnsupported) {
		code = "CHROME_UNSUPPORTED"
	}
	return browserinstall.Installation{}, code
}

func (l *chromeLauncher) Check(ctx context.Context) model.BrowserAvailability {
	installation, code := l.find(ctx)
	return model.BrowserAvailability{Available: code == "AVAILABLE", Code: code, Version: installation.Version}
}

func (l *chromeLauncher) Start(ctx context.Context, options LaunchOptions) (Process, error) {
	installation, code := l.find(ctx) // Recheck the bundle for every new process.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if code != "AVAILABLE" {
		return nil, &Error{Code: code}
	}
	args, profile, err := chromeArguments(options)
	if err != nil {
		return nil, &Error{Code: "CHROME_LAUNCH_FAILED"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	process, err := l.start(installation.Executable, args, browserinstall.Environment(), profile)
	if err != nil {
		return nil, &Error{Code: "CHROME_LAUNCH_FAILED"}
	}
	return process, nil
}

func chromeArguments(options LaunchOptions) ([]string, string, error) {
	fail := func() ([]string, string, error) { return nil, "", errors.New("invalid launch options") }
	if !filepath.IsAbs(options.ProfileDir) {
		return fail()
	}
	info, err := os.Lstat(options.ProfileDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !profileOwnedByCurrentUser(info) {
		return fail()
	}
	profile, err := filepath.EvalSymlinks(options.ProfileDir)
	if err != nil {
		return fail()
	}
	proxy, err := url.Parse(options.ProxyURL)
	if err != nil || proxy.Scheme != "http" || proxy.User != nil || proxy.Path != "" || proxy.RawQuery != "" || proxy.Fragment != "" {
		return fail()
	}
	ip := net.ParseIP(proxy.Hostname())
	port, err := strconv.Atoi(proxy.Port())
	if ip == nil || !ip.IsLoopback() || err != nil || port < 1 || port > 65535 {
		return fail()
	}
	target, err := url.Parse(options.TargetURL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil || strings.IndexFunc(options.TargetURL, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return fail()
	}
	if len(options.SPKI) > 128 {
		return fail()
	}
	for _, hash := range options.SPKI {
		decoded, err := base64.StdEncoding.DecodeString(hash)
		if err != nil || len(decoded) != 32 || base64.StdEncoding.EncodeToString(decoded) != hash {
			return fail()
		}
	}
	args := []string{
		"--user-data-dir=" + profile,
		"--no-first-run", "--no-default-browser-check", "--disable-sync",
		"--proxy-server=" + proxy.String(),
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	}
	if len(options.SPKI) > 0 {
		args = append(args, "--ignore-certificate-errors-spki-list="+strings.Join(options.SPKI, ","))
	}
	return append(args, "--new-window", options.TargetURL), profile, nil
}
