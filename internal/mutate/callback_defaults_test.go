package mutate

import (
	"net"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Built-in network probes may target local services or reserved test domains.
func TestBuiltInCallbacksAvoidThirdPartyHosts(t *testing.T) {
	uri := regexp.MustCompile(`(?:https?|ldap|rmi|dns|gopher)://[^\s"'<>}]+`)
	values := append([]string(nil), fuzzStrings...)
	for _, entries := range builtinHeaderDict {
		values = append(values, entries...)
	}
	for _, value := range values {
		for _, raw := range uri.FindAllString(value, -1) {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			host := u.Hostname()
			if net.ParseIP(host) == nil && host != "localhost" && !strings.HasSuffix(host, ".invalid") {
				t.Errorf("built-in probe contacts third-party host %q", host)
			}
		}
	}
	for _, host := range builtinHeaderDict["X-Forwarded-Host"] {
		if host != "localhost" && !strings.HasSuffix(host, ".invalid") {
			t.Errorf("unsafe host default %q", host)
		}
	}
}
