package httputil

import (
	"strings"
	"testing"
)

// Validation must not normalize byte-sensitive fuzzing prefixes.
func TestTargetPrefixPreservesEscapesAndRejectsDelimiters(t *testing.T) {
	for _, suffix := range []string{"#", "#fragment", "?", "?x=1", "/a#", "/a?"} {
		if _, err := TargetPrefix("https://example.test" + suffix); err == nil {
			t.Fatalf("accepted suffix %q", suffix)
		}
	}
	for _, raw := range []string{"https://u:p@example.test", "https://:80", "ftp://example.test", "http://example.test:65536", "http://example.test:0", "http://example.test/" + strings.Repeat("a", 8192)} {
		if _, err := TargetPrefix(raw); err == nil {
			t.Fatal("invalid prefix accepted")
		}
	}
	for _, path := range []string{"", "/a%2Fb", "/a%3Fb%23c", "/a%25b", "//../x", "/путь"} {
		raw := "https://example.test" + path
		u, err := TargetPrefix(raw)
		wantURL := raw
		if path == "/путь" {
			wantURL = "https://example.test/%D0%BF%D1%83%D1%82%D1%8C"
		}
		if err != nil || u.String() != wantURL || RequestURL(raw, "/probe", "x=%2F&x=2", false) != raw+"/probe?x=%2F&x=2" {
			t.Fatal("prefix changed", path, err)
		}
	}
}
