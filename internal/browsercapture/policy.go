package browsercapture

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Public codes never contain URLs, process output, filesystem paths or secrets.
type Error struct{ Code string }

func (e *Error) Error() string { return e.Code }

func fail(code string) error { return &Error{Code: code} }

// Origin preserves the effective port and rejects ambiguous authorities.
func Origin(u *url.URL) (string, error) {
	if u == nil || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(u.Host, "%\\/?#@ \r\n\t") || strings.HasSuffix(u.Host, ":") {
		return "", fail("INVALID_BROWSER_CAPTURE")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 || strings.HasSuffix(host, ".") {
		return "", fail("INVALID_BROWSER_CAPTURE")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", fail("INVALID_BROWSER_CAPTURE")
		}
	} else {
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", fail("INVALID_BROWSER_CAPTURE")
			}
			for _, c := range label {
				if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
					return "", fail("INVALID_BROWSER_CAPTURE")
				}
			}
		}
	}
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if u.Port() != "" {
		n, err := strconv.Atoi(u.Port())
		if err != nil || n < 1 || n > 65535 {
			return "", fail("INVALID_BROWSER_CAPTURE")
		}
		port = n
	}
	return u.Scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// The target grants its exact origin; auxiliary origins always require explicit input.
func Normalize(in model.BrowserCaptureConfig) (model.BrowserCaptureConfig, error) {
	id, err := uuid.Parse(in.ID)
	if err != nil {
		return in, fail("INVALID_BROWSER_CAPTURE")
	}
	in.ID = id.String()
	if len(in.TargetURL) == 0 || len(in.TargetURL) > 8192 || strings.ContainsAny(in.TargetURL, "\x00\r\n") {
		return in, fail("INVALID_BROWSER_CAPTURE")
	}
	u, err := url.Parse(in.TargetURL)
	if err != nil {
		return in, fail("INVALID_BROWSER_CAPTURE")
	}
	base, err := Origin(u)
	if err != nil {
		return in, err
	}
	if len(in.AllowedOrigins) > 17 {
		return in, fail("INVALID_BROWSER_CAPTURE")
	}
	seen := map[string]bool{base: true}
	for _, raw := range in.AllowedOrigins {
		if len(raw) > 2048 || strings.ContainsAny(raw, "?#\x00\r\n") {
			return in, fail("INVALID_BROWSER_CAPTURE")
		}
		v, err := url.Parse(raw)
		if err != nil || v.Path != "" && v.Path != "/" || v.RawPath != "" {
			return in, fail("INVALID_BROWSER_CAPTURE")
		}
		origin, err := Origin(v)
		if err != nil {
			return in, err
		}
		seen[origin] = true
	}
	// Repeated validation must accept the normalized target plus sixteen auxiliaries.
	if len(seen) > 17 {
		return in, fail("INVALID_BROWSER_CAPTURE")
	}
	in.AllowedOrigins = make([]string, 0, len(seen))
	for origin := range seen {
		in.AllowedOrigins = append(in.AllowedOrigins, origin)
	}
	sort.Strings(in.AllowedOrigins)
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Path == "" {
		u.Path = "/"
	}
	in.TargetURL = u.String()
	return in, nil
}

func pagination(limit, offset int) error {
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return fail("INVALID_PAGINATION")
	}
	return nil
}

func validID(id string) error {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id {
		return fmt.Errorf("%w", fail("INVALID_BROWSER_CAPTURE"))
	}
	return nil
}
