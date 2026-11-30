package logging

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestURLForLog(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"https://user:password@example.test/path?token=secret#fragment", "https://example.test/path"},
		{"http://example.test:8080/path?", "http://example.test:8080/path"},
		{"http://example.test/path", "http://example.test/path"},
		{"http://user:password@example.test/%zz?token=secret", ""},
		{"data:secret?token=secret", ""},
	} {
		if got := URLForLog(tc.raw); got != tc.want {
			t.Errorf("redacted URL=%q, want %q", got, tc.want)
		}
	}
	if got := URLForLog("http://example.test/" + strings.Repeat("a", 3000) + "?token=secret"); len(got) > 2048 || strings.Contains(got, "secret") {
		t.Fatal("log URL is unbounded or exposes query")
	}
}
func TestErrorForLogPreservesOriginalAndCause(t *testing.T) {
	const raw = "http://user:password@example.test/path?token=secret"
	inner := &url.Error{Op: "dial", URL: raw, Err: context.DeadlineExceeded}
	original := &url.Error{Op: "Get", URL: raw, Err: fmt.Errorf("transport: %w", inner)}
	safe := ErrorForLog(original)
	if strings.Contains(safe.Error(), "secret") || strings.Contains(safe.Error(), "password") || strings.Contains(safe.Error(), "user") {
		t.Fatal("URL error was not redacted")
	}
	if !errors.Is(safe, context.DeadlineExceeded) {
		t.Fatal("error cause was lost")
	}
	if original.URL != raw || inner.URL != raw {
		t.Fatal("original errors changed")
	}
	if ErrorForLog(nil) != nil || ErrorForLog(context.Canceled) != context.Canceled {
		t.Fatal("ordinary errors changed")
	}
}
