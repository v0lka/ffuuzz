package crawler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestFetchRedactsRequestURLAndPreservesErrorCause(t *testing.T) {
	for _, cause := range []error{errors.New("connection refused"), context.Canceled, context.DeadlineExceeded} {
		r := &run{ctx: context.Background(), cfg: model.CrawlConfig{MaxBodyBytes: 1024},
			client: &http.Client{Transport: failingTransport{cause}}}
		_, _, err := r.fetch(http.MethodGet, "https://user:password@example.test/path?token=secret#fragment", nil, nil)
		if err == nil || !errors.Is(err, cause) {
			t.Fatalf("transport error lost its cause: %v", err)
		}
		for _, secret := range []string{"user", "password", "token", "secret", "fragment"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("request error disclosed %q: %v", secret, err)
			}
		}
		if !strings.Contains(err.Error(), "https://example.test/path") {
			t.Fatalf("request error lost the safe endpoint: %v", err)
		}
	}
}

func TestRedactedURLRemovesCredentialsAndQuery(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:password@example.test/path?token=secret#fragment": "https://example.test/path",
		"https://example.test/path?#%61":                                "https://example.test/path",
		"https://example.test/a%2Fb?x=1&x=2":                            "https://example.test/a%2Fb",
		"http://[::1]:8080/path":                                        "http://[::1]:8080/path",
		"https://example.test/%zz?secret":                               "",
	} {
		if got := redactedURL(raw); got != want {
			t.Errorf("redactedURL(%q) = %q, want %q", raw, got, want)
		}
	}
}
