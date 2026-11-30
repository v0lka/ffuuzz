package mutate

import (
	"html"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

var llmURLLiteral = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*:)?//[^\s"'<>\\]+`)
var llmHostLiteral = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}_-]*(?:\.[\p{L}\p{N}][\p{L}\p{N}_-]*)+`)
var llmIPv6Literal = regexp.MustCompile(`\[[0-9a-fA-F:.%]+\]`)

// Generated network destinations are restricted to synthetic or local hosts.
// Decode common URL/HTML wrappers before checking, without resolving any host.
func llmPayloadNetworkSafe(value string) bool {
	for i := 0; i < 16; i++ {
		next := html.UnescapeString(value)
		if decoded, err := url.PathUnescape(next); err == nil {
			next = decoded
		}
		if next == value {
			break
		}
		value = next
		if i == 15 {
			return false
		}
	}
	for _, literal := range llmURLLiteral.FindAllString(value, -1) {
		if strings.HasPrefix(literal, "//") {
			literal = "http:" + literal
		}
		u, err := url.Parse(literal)
		if err != nil || u.User != nil || !llmSyntheticHost(u.Hostname()) {
			return false
		}
	}
	for _, literal := range llmHostLiteral.FindAllString(value, -1) {
		if !llmSyntheticHost(literal) {
			return false
		}
	}
	for _, literal := range llmIPv6Literal.FindAllString(value, -1) {
		if !llmSyntheticHost(strings.Trim(literal, "[]")) {
			return false
		}
	}
	return true
}

func llmSyntheticHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".invalid") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().IsLoopback()
	}
	return false
}
