package mitm

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

func TestProxyAuthorizationBeforeForwardOrConnect(t *testing.T) {
	token := strings.Repeat("p", 32)
	p := New(Config{AuthToken: token, Logger: zerolog.Nop()})
	defer func() { _ = p.Shutdown(context.Background()) }()
	for _, method := range []string{"GET", "CONNECT"} {
		for _, value := range []string{"", "Bearer wrong", "Basic ignored"} {
			r := httptest.NewRequest(method, "http://example.invalid/", nil)
			r.Header.Set("Proxy-Authorization", value)
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != 407 {
				t.Fatalf("%s %q: %d", method, value, w.Code)
			}
		}
	}
	r := httptest.NewRequest("GET", "http://example.invalid/", nil)
	r.Header.Set("Proxy-Authorization", "Bearer "+token)
	r.Header.Set("Authorization", "Bearer target-secret")
	if !p.authorized(httptest.NewRecorder(), r) || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Authorization") != "Bearer target-secret" {
		t.Fatal("proxy credential leak or target credential changed")
	}
	if err := config.ValidateProxyAccess("0.0.0.0:8080", ""); err == nil {
		t.Fatal("unauthenticated network proxy accepted")
	}
	if err := config.ValidateProxyAccess("0.0.0.0:8080", token); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "/loop", nil))
	if w.Code != 400 {
		t.Fatal("origin-form recursion accepted")
	}
}
