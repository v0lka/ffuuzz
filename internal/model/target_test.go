package model

import (
	"net/url"
	"testing"
)

func TestTargetOrigin(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"example.com", "https://example.com:8443"},
		{"127.0.0.1", "https://127.0.0.1:8443"},
		{"::1", "https://[::1]:8443"},
		{"2001:db8::1", "https://[2001:db8::1]:8443"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			target := TargetInfo{Scheme: "https", Host: tc.host, Port: 8443, Path: "/ignored"}
			got := target.Origin()
			u, err := url.Parse(got)
			if err != nil || got != tc.want || u.Hostname() != tc.host || u.Port() != "8443" {
				t.Fatalf("origin=%q url=%v error=%v", got, u, err)
			}
		})
	}
}
