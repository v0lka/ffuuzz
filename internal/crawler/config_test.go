package crawler

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestScopeLimitSurvivesAPIAndServiceValidation(t *testing.T) {
	c := model.CrawlConfig{TargetURL: "https://example.test/"}
	for i := 0; i < 16; i++ {
		c.ScopeOrigins = append(c.ScopeOrigins, fmt.Sprintf("https://scope%d.example.test", i))
	}
	normalized, err := Normalize(c)
	if err != nil {
		t.Fatal(err)
	}
	validatedAgain, err := Normalize(normalized)
	if err != nil || len(validatedAgain.ScopeOrigins) != 17 {
		t.Fatalf("API config rejected by service: origins=%v err=%v", validatedAgain.ScopeOrigins, err)
	}
	c.ScopeOrigins = append(c.ScopeOrigins, "https://excess.example.test")
	if _, err := Normalize(c); err == nil {
		t.Fatal("accepted more than sixteen additional origins")
	}
}

// Validate setup before job creation and detach retained actions from caller slices.
func TestBrowserSetupValidationAndOwnership(t *testing.T) {
	base := model.CrawlConfig{TargetURL: "https://example.test/app/", Mode: "browser", PathPrefix: "/app", BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: "https://example.test/app/login"}, {Action: "fill", Selector: "#password", Value: "private"}, {Action: "click", Selector: "button"}, {Action: "wait_visible", Selector: "#ready"}}}
	normalized, err := Normalize(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Normalize(normalized); err != nil || normalized.BrowserStepTimeoutMS != 10000 {
		t.Fatal("non-idempotent browser configuration")
	}
	base.BrowserSteps[1].Value = "changed"
	if normalized.BrowserSteps[1].Value != "private" {
		t.Fatal("retained caller-owned steps")
	}
	for _, step := range []model.CrawlBrowserStep{
		{Action: "javascript", Value: "alert(1)"}, {Action: "navigate", URL: "file:///etc/passwd"},
		{Action: "navigate", URL: "https://foreign.test/app/login"}, {Action: "navigate", URL: "https://example.test/outside"},
		{Action: "navigate", URL: "https://example.test/app/login", Selector: "x"},
		{Action: "fill", Selector: ""}, {Action: "click", Selector: "button", Value: "secret"},
		{Action: "wait_visible", Selector: "#ok", URL: "https://example.test/app/"},
		{Action: "fill", Selector: "#x", Value: strings.Repeat("x", 4097)},
		{Action: "fill", Selector: "#x\x00"},
	} {
		cfg := normalized
		cfg.BrowserSteps = []model.CrawlBrowserStep{step}
		if _, err := Normalize(cfg); err == nil {
			t.Fatalf("accepted invalid action %q", step.Action)
		}
	}
	for _, change := range []func(*model.CrawlConfig){
		func(c *model.CrawlConfig) { c.Mode = "http" },
		func(c *model.CrawlConfig) { c.BrowserStepTimeoutMS = -1 },
		func(c *model.CrawlConfig) { c.BrowserStepTimeoutMS = 120001 },
		func(c *model.CrawlConfig) { c.BrowserSteps = make([]model.CrawlBrowserStep, 21) },
		func(c *model.CrawlConfig) { c.BrowserReadySelector = strings.Repeat("x", 1025) },
	} {
		cfg := normalized
		change(&cfg)
		if _, err := Normalize(cfg); err == nil {
			t.Fatal("accepted invalid browser limits")
		}
	}
}

func TestScopeRejectsSiblingDotEscapeAndForeignOrigins(t *testing.T) {
	c, err := Normalize(model.CrawlConfig{TargetURL: "https://example.test/api/", PathPrefix: "/api"})
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]bool{"https://example.test/api": true, "https://example.test/api/a%2Fb": true, "https://example.test:443/api/ok": true, "https://example.test/application": false, "https://example.test/api/../admin": false, "https://example.test/api/%2e%2e/admin": false, "http://example.test/api": false, "https://other.test/api": false} {
		u, _ := url.Parse(raw)
		if got := inScope(c, u); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}

func TestBrowserScopeMatchesCanonicalPorts(t *testing.T) {
	const raw = "https://[::1]:08443/a%2Fb?x=2&x=1#page"
	cfg, err := Normalize(model.CrawlConfig{TargetURL: raw, Mode: "browser", ScopeOrigins: []string{"https://example.test:00443"}})
	if err != nil || cfg.TargetURL != raw || !reflect.DeepEqual(cfg.ScopeOrigins, []string{"https://[::1]:8443", "https://example.test"}) {
		t.Fatalf("normalization changed the target or produced the wrong origins: %+v %v", cfg, err)
	}
	for raw, allowed := range map[string]bool{
		"https://[::1]:8443/a%2Fb": true, "https://[::1]:8444/a%2Fb": false,
		"https://example.test/": true, "https://example.test:0443/": true, "http://example.test/": false,
	} {
		u, err := url.Parse(raw)
		if err != nil || inScope(cfg, u) != allowed {
			t.Errorf("scope for %s, want %v: %v", raw, allowed, err)
		}
	}
}

// Discovery, setup and forwarding share the same path boundary without rewriting URLs.
func TestScopeChecksNestedPathInterpretations(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/api/a%2Fb?q=%252e%252e", true}, {"/api/%61", true}, {"/api/日本語", true},
		{"/api/a%252fb", true}, {"/api/a/../b", true},
		{"/api/%252e%252e/admin", false}, {"/api/%25252E%25252e/admin", false},
		{"/api/..%5cadmin", false}, {"/api/..%255Cadmin", false},
		{"/api/a%252f..%252f..%252fadmin", false},
		{"/api%5cchild", false}, {"/application", false},
		{"/api/%25zz", false}, {"/api/%" + strings.Repeat("25", 9) + "2e", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := captureRun(t, nil)
			r.cfg, _ = Normalize(model.CrawlConfig{TargetURL: "https://example.test/api/", PathPrefix: "/api"})
			req, err := http.NewRequest(http.MethodGet, "https://example.test"+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := *req.URL
			if got := inScope(r.cfg, req.URL); got != tc.want {
				t.Errorf("inScope=%v, want %v", got, tc.want)
			}
			if err := r.gate(context.Background(), req); (err == nil) != tc.want {
				t.Errorf("forwarding gate: %v, allowed=%v", err, tc.want)
			}
			if !reflect.DeepEqual(before, *req.URL) {
				t.Fatal("scope check rewrote the wire URL")
			}
		})
	}
	// Full-origin discovery keeps its existing interpretation; only restricted paths tighten.
	u, _ := url.Parse("https://example.test/api/%252e%252e/admin")
	if !inScope(model.CrawlConfig{ScopeOrigins: []string{"https://example.test"}, PathPrefix: "/"}, u) {
		t.Fatal("full-origin scope unexpectedly restricted paths")
	}
}

func TestNormalizeRejectsAmbiguousPathSetup(t *testing.T) {
	for _, p := range []string{"/api/%252e%252e/admin", "/api/..%5cadmin"} {
		for _, cfg := range []model.CrawlConfig{
			{TargetURL: "https://example.test" + p, PathPrefix: "/api"},
			{TargetURL: "https://example.test/api/", PathPrefix: "/api", Login: []model.CrawlLoginStep{{URL: "https://example.test" + p, Method: "POST"}}},
			{TargetURL: "https://example.test/api/", PathPrefix: "/api", Mode: "browser", BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: "https://example.test" + p}}},
		} {
			if _, err := Normalize(cfg); err == nil {
				t.Fatalf("accepted ambiguous setup: mode=%s, target=%s", cfg.Mode, cfg.TargetURL)
			}
		}
	}
	for _, prefix := range []string{"/api%2fchild", "/api\\child"} {
		if _, err := Normalize(model.CrawlConfig{TargetURL: "https://example.test/api/", PathPrefix: prefix}); err == nil {
			t.Fatalf("accepted ambiguous path prefix %q", prefix)
		}
	}
}

func TestDiscoveryKeepsQueriesAndDoesNotSubmitPOSTForms(t *testing.T) {
	u, _ := url.Parse("https://example.test/app/")
	links := extractedLinkStrings(u, []byte(`<a href="a%2Fb?x=1&x=2#anchor">x</a><form action="search"><input name="q" value="a"><input name="q" value="b"></form><form method="post" action="delete"><input name="id" value="1"></form><script>fetch('/app/api');</script>`), true)
	want := []string{"https://example.test/app/a%2Fb?x=1&x=2#anchor", "https://example.test/app/search?q=a&q=b", "https://example.test/app/api"}
	if !reflect.DeepEqual(links, want) {
		t.Fatalf("%v", links)
	}
}

func TestNormalizeRejectsInvalidBudgetsAndLogin(t *testing.T) {
	for _, c := range []model.CrawlConfig{{TargetURL: "file:///etc/passwd"}, {TargetURL: "https://example.test", MaxRequests: -1}, {TargetURL: "https://example.test", ScopeOrigins: []string{"https://else.test/path"}}, {TargetURL: "https://example.test", Login: []model.CrawlLoginStep{{URL: "https://else.test/login", Method: "POST"}}}, {TargetURL: "https://example.test", Headers: map[string][]string{"X-Test": {"a\r\nb"}}}, {TargetURL: "https://example.test:99999"}} {
		if _, err := Normalize(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestNormalizeLimitsDecodedLoginBody(t *testing.T) {
	const limit = 1024
	for _, size := range []int{limit, limit + 1, limit + 2} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			cfg := model.CrawlConfig{
				TargetURL: "https://example.test/", MaxBodyBytes: limit,
				Login: []model.CrawlLoginStep{{
					URL: "https://example.test/login", Method: http.MethodPost,
					BodyB64: base64.StdEncoding.EncodeToString(make([]byte, size)),
				}},
			}
			_, err := Normalize(cfg)
			if (err != nil) != (size > limit) {
				t.Fatalf("Normalize with a %d-byte login body and limit %d: %v", size, limit, err)
			}
		})
	}
}
