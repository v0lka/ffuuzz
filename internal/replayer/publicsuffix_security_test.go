package replayer

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestWorkerCookieJarPublicSuffixBoundaries(t *testing.T) {
	for _, tc := range []struct{ source, sibling, suffix string }{
		{"alpha.co.uk", "beta.co.uk", "co.uk"},
		{"alpha.github.io", "beta.github.io", "github.io"},
		{"alpha.com", "beta.com", "com"},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			source, err := url.Parse("https://" + tc.source + "/")
			if err != nil {
				t.Fatal(err)
			}
			sibling, err := url.Parse("https://" + tc.sibling + "/")
			if err != nil {
				t.Fatal(err)
			}
			subdomain, err := url.Parse("https://api." + tc.source + "/")
			if err != nil {
				t.Fatal(err)
			}
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			wc.CookieJar.SetCookies(source, []*http.Cookie{{Name: "bad", Value: "injected", Domain: tc.suffix, Path: "/"}})
			fromSource, fromSibling := wc.CookieJar.Cookies(source), wc.CookieJar.Cookies(sibling)
			if len(fromSource) != 0 || len(fromSibling) != 0 {
				t.Fatalf("public-suffix cookie accepted: source=%v sibling=%v", fromSource, fromSibling)
			}
			wc.CookieJar.SetCookies(source, []*http.Cookie{
				{Name: "hostonly", Value: "ok", Path: "/"},
				{Name: "domain", Value: "ok", Domain: tc.source, Path: "/"},
			})
			if cookies := wc.CookieJar.Cookies(source); len(cookies) != 2 {
				t.Fatalf("valid own-host cookies lost: %v", cookies)
			}
			if cookies := wc.CookieJar.Cookies(subdomain); len(cookies) != 1 || cookies[0].Name != "domain" || cookies[0].Value != "ok" {
				t.Fatalf("valid subdomain cookie scope changed: %v", cookies)
			}
			if cookies := wc.CookieJar.Cookies(sibling); len(cookies) != 0 {
				t.Fatalf("cookies escaped to an unrelated site: %v", cookies)
			}
		})
	}
}

func TestWorkerCookieJarPreservesLocalSessions(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			target, err := url.Parse("http://" + host + ":8080/")
			if err != nil {
				t.Fatal(err)
			}
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			wc.CookieJar.SetCookies(target, []*http.Cookie{
				{Name: "hostonly", Value: "ok", Path: "/"},
				{Name: "domain", Value: "ok", Domain: host, Path: "/"},
			})
			if cookies := wc.CookieJar.Cookies(target); len(cookies) != 2 {
				t.Fatalf("valid local session cookies lost: %v", cookies)
			}
		})
	}
}
