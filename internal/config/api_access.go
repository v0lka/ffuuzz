package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// LocalAPIHost deliberately does not resolve arbitrary DNS names. A name that
// resolves to loopback today must not become an unauthenticated network bind.
func LocalAPIHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateAPIToken(token string) error {
	if token != "" && (len(token) < 32 || strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0) {
		return fmt.Errorf("FFUUZZ_API_TOKEN must contain at least 32 bytes and no whitespace or control characters")
	}
	return nil
}

// NormalizeAPIOrigin accepts origins only, never URL credentials, paths or
// wildcard patterns. Explicit default ports describe the same browser origin.
func NormalizeAPIOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("API origins must be HTTP(S) origins without credentials, paths or wildcards")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "*") {
		return "", fmt.Errorf("wildcard API origins are not allowed")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid API origin port")
		}
		port = strconv.Itoa(n)
	}
	if port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https" {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host, nil
}

// ValidateAPIAccess is called before serve opens the database or listeners.
// Stdio MCP does not expose the REST listener and need not enable network access.
func ValidateAPIAccess(address, token string, origins []string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("API address must contain a host and port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid API listen port")
	}
	if err := validateAPIToken(token); err != nil {
		return err
	}
	if !LocalAPIHost(host) && token == "" {
		return fmt.Errorf("network API listening requires FFUUZZ_API_TOKEN (at least 32 bytes)")
	}
	for _, origin := range origins {
		if _, err := NormalizeAPIOrigin(origin); err != nil {
			return err
		}
	}
	return nil
}
