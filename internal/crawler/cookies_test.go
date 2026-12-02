package crawler

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
)

func TestSandboxAuxiliaryResponseFollowsBrowserCookieDomain(t *testing.T) {
	for _, tc := range []struct {
		mode, target, requested string
		want                    bool
	}{
		{"browser", "https://app.example.com", "https://app.example.com/page", false},
		{"browser", "https://app.example.com", "https://static.example.com/page", true},
		{"browser", "https://app.example.com", "https://static.example.org/page", false},
		{"browser", "http://127.0.0.1:8080", "http://127.0.0.1:8081/page", true},
		{"browser", "http://[::1]:8080", "http://[::1]:8081/page", true},
		{"http", "http://127.0.0.1:8080", "http://127.0.0.1:8081/page", false},
	} {
		target, _ := url.Parse(tc.target)
		req, _ := http.NewRequest(http.MethodGet, tc.requested, nil)
		cfg := model.CrawlConfig{Mode: tc.mode, TargetURL: tc.target, ScopeOrigins: []string{origin(target)}}
		if got := SandboxAuxiliaryResponse(cfg, req); got != tc.want {
			t.Errorf("%s %s → %s: sandbox=%t, want %t", tc.mode, tc.target, tc.requested, got, tc.want)
		}
	}
}

// Expiration is maintained during HTTP crawling, independent of browser launch.
func TestHTTPCookieMetadataExpiresWithoutSnapshot(t *testing.T) {
	for _, access := range []string{"read", "write"} {
		t.Run(access, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				jar := newCrawlCookieJar()
				u, _ := url.Parse("https://example.test/app/login")
				jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "retained", Path: "/app", Secure: true, HttpOnly: true}})
				for i := range 512 {
					jar.SetCookies(u, []*http.Cookie{{Name: fmt.Sprintf("expired%d", i), Value: "v", MaxAge: 1, Path: "/"}})
				}
				time.Sleep(2 * time.Second)
				if access == "read" {
					cookies := jar.Cookies(u)
					if len(cookies) != 1 || cookies[0].Name != "session" {
						t.Fatal("active HTTP authentication cookie changed", cookies)
					}
				} else {
					jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "updated", Path: "/app", Secure: true, HttpOnly: true}})
				}
				if len(jar.entries) != 1 {
					t.Fatal("expired metadata retained", len(jar.entries))
				}
				entries := jar.snapshot()
				if len(entries) != 1 || entries[0].Cookie.Name != "session" || entries[0].Cookie.Path != "/app" || !entries[0].Cookie.Secure || !entries[0].Cookie.HttpOnly {
					t.Fatal("browser handoff lost active cookie attributes", entries)
				}
			})
		})
	}
}

// Matching values do not identify cookies: host/domain/path/name define scope.
func TestBrowserCookieSnapshotPreservesFinalAcceptedIdentities(t *testing.T) {
	u, _ := url.Parse("https://app.example.com/app/login")
	jar := newCrawlCookieJar()
	jar.SetCookies(u, []*http.Cookie{
		{Name: "session", Value: "same", Path: "/"},
		{Name: "session", Value: "same", Path: "/app"},
		{Name: "scoped", Value: "v", Path: "/app", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 60},
		{Name: "default", Value: "path"},
	})
	jar.SetCookies(u, []*http.Cookie{
		{Name: "session", Value: "same", Path: "/app", MaxAge: -1},
		{Name: "session", Value: "same", Path: "/", Domain: "com"},
		{Name: "session", Value: "same", Path: "/", Domain: "foreign.example.com"},
		{Name: "session", Value: "same", Path: "/app", Domain: "example.com", Expires: time.Now().Add(-time.Hour)},
	})
	entries := jar.snapshot()
	if len(entries) != 3 {
		t.Fatalf("deleted or rejected cookies retained: %+v", entries)
	}
	for _, entry := range entries {
		c := entry.Cookie
		switch c.Name {
		case "session":
			if c.Path != "/" || c.Domain != "" {
				t.Fatal("resurrected another cookie identity")
			}
		case "default":
			if c.Path != "/app" {
				t.Fatal("wrong default path")
			}
		case "scoped":
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || !c.Expires.After(time.Now()) {
				t.Fatal("lost security attributes")
			}
		default:
			t.Fatal("unexpected cookie")
		}
	}
	// Explicit same-host Domain replaces host-only metadata under the same key.
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "replacement", Path: "/", Domain: "app.example.com"}})
	entries = jar.snapshot()
	if len(entries) != 3 {
		t.Fatal("duplicate storage identity")
	}
	for _, entry := range entries {
		if entry.Cookie.Name == "session" && (entry.Cookie.Value != "replacement" || entry.Cookie.Domain != "app.example.com") {
			t.Fatal("old host-only metadata survived replacement")
		}
	}
}

func TestBrowserCookieDefaultPathDoesNotCleanSegments(t *testing.T) {
	for raw, want := range map[string]string{"https://example.test/app//login": "/app/", "https://example.test/app/../login": "/app/..", "https://example.test/login": "/", "https://example.test/app/login/": "/app/login"} {
		u, _ := url.Parse(raw)
		jar := newCrawlCookieJar()
		jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "v"}})
		entries := jar.snapshot()
		if len(entries) != 1 || entries[0].Cookie.Path != want {
			t.Fatalf("default path for %s: %+v", raw, entries)
		}
	}
}

func TestBrowserCookieSnapshotExpiresDeletedVariants(t *testing.T) {
	u, _ := url.Parse("https://example.test/app/login")
	jar := newCrawlCookieJar()
	jar.SetCookies(u, []*http.Cookie{{Name: "same", Value: "v", Path: "/"}, {Name: "same", Value: "v", Path: "/app"}})
	jar.SetCookies(u, []*http.Cookie{{Name: "same", Value: "v", Path: "/app", Expires: time.Now().Add(-time.Hour)}})
	entries := jar.snapshot()
	if len(entries) != 1 || entries[0].Cookie.Path != "/" {
		t.Fatal("expired path variant resurrected")
	}
	// Snapshot also excludes a cookie that expires between login and browser launch.
	for key, entry := range jar.entries {
		entry.Cookie.Expires = time.Now().Add(-time.Second)
		jar.entries[key] = entry
	}
	if len(jar.snapshot()) != 0 {
		t.Fatal("expired cookie transferred")
	}
}

// Equal-path domain variants keep their creation order; IP hosts keep distinct keys.
func TestBrowserCookieOrderAndIPv6Identities(t *testing.T) {
	jar := newCrawlCookieJar()
	u, _ := url.Parse("https://app.example.com/")
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "host", Path: "/"}, {Name: "session", Value: "parent", Domain: "example.com", Path: "/"}})
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "host-new", Path: "/"}})
	entries := jar.snapshot()
	actual := jar.Cookies(u)
	if len(entries) != 2 || len(actual) != 2 || entries[0].Cookie.Value != actual[0].Value || entries[1].Cookie.Value != actual[1].Value {
		t.Fatal("cookie creation order changed")
	}
	jar = newCrawlCookieJar()
	for _, host := range []string{"[::1]", "[::2]"} {
		u, _ = url.Parse("https://" + host + "/")
		jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: host, Path: "/"}})
	}
	if len(jar.snapshot()) != 2 {
		t.Fatal("IPv6 host-only cookie identities collided")
	}
}
