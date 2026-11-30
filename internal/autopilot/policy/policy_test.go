package policy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func source() document {
	return document{SchemaVersion: 1,
		Targets:     []target{{Origin: "https://example.test", AllowPaths: []string{"/api"}, ExcludePaths: []string{"/api/private"}, Methods: []string{"GET", "POST"}}},
		Credentials: []credential{}, Tools: map[string][]string{"recon": {"inspect_inputs"}, "fuzzer": {"start_campaign", "stop_campaign"}}, Redirects: "same_origin"}
}

func parseDocument(t *testing.T, doc document) *Policy {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err, string(raw))
	}
	return p
}

func request(t *testing.T, raw string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStrictDocument(t *testing.T) {
	raw, _ := json.Marshal(source())
	for name, invalid := range map[string][]byte{
		"empty":             nil,
		"null":              []byte("null"),
		"array":             []byte("[]"),
		"trailing":          append(append([]byte{}, raw...), []byte(" {}")...),
		"duplicate":         []byte(strings.Replace(string(raw), `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1)),
		"escaped duplicate": []byte(strings.Replace(string(raw), `"schema_version":1`, `"schema_version":1,"schema\u005fversion":1`, 1)),
		"case alias":        []byte(strings.Replace(string(raw), `"schema_version":1`, `"Schema_Version":1`, 1)),
		"unknown root":      []byte(strings.Replace(string(raw), `"schema_version":1`, `"schema_version":1,"other":true`, 1)),
		"unknown nested":    []byte(strings.Replace(string(raw), `"origin":`, `"other":true,"origin":`, 1)),
		"missing":           []byte(strings.Replace(string(raw), `"credentials":[],`, "", 1)),
		"null tools":        []byte(strings.Replace(string(raw), `"tools":{"fuzzer":["start_campaign","stop_campaign"],"recon":["inspect_inputs"]}`, `"tools":null`, 1)),
		"invalid utf8":      append([]byte{'"'}, 0xff, '"'),
		"oversize":          []byte(strings.Repeat(" ", MaxBytes+1)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(invalid); !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted malformed policy: %s", invalid)
			}
		})
	}
	for name, edit := range map[string]func(*document){
		"version":           func(d *document) { d.SchemaVersion = 2 },
		"no targets":        func(d *document) { d.Targets = []target{} },
		"null exclusions":   func(d *document) { d.Targets[0].ExcludePaths = nil },
		"no paths":          func(d *document) { d.Targets[0].AllowPaths = []string{} },
		"duplicate targets": func(d *document) { d.Targets = append(d.Targets, d.Targets[0]) },
		"duplicate paths":   func(d *document) { d.Targets[0].AllowPaths = []string{"/api", "/api"} },
		"duplicate methods": func(d *document) { d.Targets[0].Methods = []string{"GET", "GET"} },
		"connect":           func(d *document) { d.Targets[0].Methods = []string{"CONNECT"} },
		"trace":             func(d *document) { d.Targets[0].Methods = []string{"TRACE"} },
		"lowercase method":  func(d *document) { d.Targets[0].Methods = []string{"get"} },
		"unknown role":      func(d *document) { d.Tools["admin"] = []string{} },
		"overbroad tools":   func(d *document) { d.Tools["recon"] = []string{"start_campaign"} },
		"redelegation":      func(d *document) { d.Tools["fuzzer"] = []string{"delegate_role"} },
		"null tool list":    func(d *document) { d.Tools["triage"] = nil },
		"duplicate tools":   func(d *document) { d.Tools["recon"] = []string{"inspect_inputs", "inspect_inputs"} },
		"redirect":          func(d *document) { d.Redirects = "all" },
	} {
		t.Run(name, func(t *testing.T) {
			doc := source()
			edit(&doc)
			encoded, _ := json.Marshal(doc)
			if _, err := Parse(encoded); !errors.Is(err, ErrInvalid) {
				t.Fatal("accepted invalid document", string(encoded))
			}
		})
	}
}

func TestExactOriginAndVirtualHost(t *testing.T) {
	p := parseDocument(t, source())
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"https://example.test/api", true},
		{"https://EXAMPLE.test:443/api", true},
		{"http://example.test/api", false},
		{"https://example.test:8443/api", false},
		{"https://other.test/api", false},
		{"https://example.test./api", false},
		{"https://user:password@example.test/api", false},
		{"https://example.test/api#fragment", false},
		{"https://example.test:0/api", false},
		{"https://example.test:65536/api", false},
		{"https://example.test:0443/api", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			err := p.AuthorizeRequest(request(t, tc.url), nil)
			if (err == nil) != tc.allowed {
				t.Fatal("authorization", err)
			}
		})
	}
	for _, host := range []string{"other.test", "example.test:8443", "user@example.test", "example.test/ignored", "example.test?", "example.test#", "example.test:", "example.test\\other"} {
		r := request(t, "https://example.test/api")
		r.Host = host
		if p.AuthorizeRequest(r, nil) == nil {
			t.Fatal("accepted Host", host)
		}
	}
	r := request(t, "https://example.test/api")
	r.Host = "EXAMPLE.test:443"
	if err := p.AuthorizeRequest(r, nil); err != nil {
		t.Fatal(err)
	}
	r.Header["hOsT"] = []string{"other.test"}
	if p.AuthorizeRequest(r, nil) == nil {
		t.Fatal("accepted second authority in header")
	}
}

func TestPolicyOriginsAndPathsRejectAmbiguity(t *testing.T) {
	for _, origin := range []string{
		"https://example.test/path", "https://example.test?", "https://example.test#", "https://example.test:", "https://example.test:0443",
		"https://example.test:0", "https://example.test:65536", "https://user:pass@example.test", "https://*.example.test",
		"https://example.test.", "https://éxample.test", "https://[fe80::1%25en0]", "https://[bad]", "https://example_test", "https:example.test",
	} {
		doc := source()
		doc.Targets[0].Origin = origin
		raw, _ := json.Marshal(doc)
		if _, err := Parse(raw); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted origin", origin)
		}
	}
	for _, path := range []string{"api", "//api", "/api/", "/api/../other", "/api/./x", "/api%2fprivate", "/api%252fprivate", "/api;version", "/api?x", "/api#x", "/api\\x", "/api\tx", "/api x", "/api\x7fx"} {
		doc := source()
		doc.Targets[0].AllowPaths = []string{path}
		raw, _ := json.Marshal(doc)
		if _, err := Parse(raw); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted prefix", path)
		}
	}
	for _, origin := range []string{"http://localhost", "https://EXAMPLE.test:443/", "http://127.0.0.1:8080", "https://[2001:db8::1]"} {
		doc := source()
		doc.Targets[0].Origin = origin
		parseDocument(t, doc)
	}
}

func TestPathExclusionsAndMethodAfterSubstitution(t *testing.T) {
	p := parseDocument(t, source())
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{"/api", true}, {"/api/x", true}, {"/api/privateer", true}, {"/api/", true},
		{"/apix", false}, {"/api/private", false}, {"/api/private/x", false}, {"/else", false},
		{"/api/../else", false}, {"/api/./x", false}, {"/api/%2e%2e/else", false},
		{"/api/%252e%252e/else", false}, {"/api/%2Fprivate", false}, {"/api/%5cprivate", false},
		{"/api//private", false}, {"//api/x", false}, {"/api/..;/else", false}, {"/api/x%00", false}, {"/api/a%09b", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			err := p.AuthorizeRequest(request(t, "https://example.test"+tc.path), nil)
			if (err == nil) != tc.allowed {
				t.Fatal(err)
			}
		})
	}
	r := request(t, "https://example.test/api")
	r.Method = "DELETE"
	if p.AuthorizeRequest(r, nil) == nil {
		t.Fatal("accepted prohibited method")
	}
	r.Method = "POST"
	r.URL.Path = "/api/private/substituted"
	if p.AuthorizeRequest(r, nil) == nil {
		t.Fatal("accepted substituted excluded destination")
	}
	r.URL.Path, r.URL.RawPath = "/api/safe", "/api/private"
	if p.AuthorizeRequest(r, nil) == nil {
		t.Fatal("accepted inconsistent raw path")
	}
}

func TestCredentialsRequireSelectedReferenceAndDestination(t *testing.T) {
	doc := source()
	doc.Targets = append(doc.Targets, target{Origin: "https://other.test", AllowPaths: []string{"/api"}, ExcludePaths: []string{}, Methods: []string{"GET"}})
	doc.Credentials = []credential{{Ref: "recording-auth:1", Destinations: []string{"https://example.test"}, Headers: []string{"Authorization", "Cookie", "X-Private"}}}
	p := parseDocument(t, doc)
	for _, header := range []string{"Authorization", "Cookie", "X-Private"} {
		t.Run(header, func(t *testing.T) {
			r := request(t, "https://example.test/api")
			r.Header[header] = []string{"secret"}
			if p.AuthorizeRequest(r, nil) == nil || p.AuthorizeRequest(r, []string{"unknown"}) == nil {
				t.Fatal("credential sent without selected reference")
			}
			if err := p.AuthorizeRequest(r, []string{"recording-auth:1"}); err != nil {
				t.Fatal(err)
			}
			r.URL.Host, r.Host = "other.test", "other.test"
			if p.AuthorizeRequest(r, []string{"recording-auth:1"}) == nil {
				t.Fatal("credential escaped destination")
			}
		})
	}
	proxy := request(t, "https://example.test/api")
	proxy.Header.Set("Proxy-Authorization", "secret")
	if p.AuthorizeRequest(proxy, []string{"recording-auth:1"}) == nil {
		t.Fatal("proxy credentials granted to URL origin")
	}
	r := request(t, "https://example.test/api")
	r.AddCookie(&http.Cookie{Name: "session", Value: "secret"})
	if p.AuthorizeRequest(r, nil) == nil {
		t.Fatal("jar cookie did not require permission")
	}
	for _, h := range []string{"X-Api-Key", "Api-Key", "X-Auth-Token", "X-Access-Token"} {
		r := request(t, "https://example.test/api")
		r.Header[h] = []string{"secret"}
		if p.AuthorizeRequest(r, []string{"recording-auth:1"}) == nil {
			t.Fatal("credential header not granted", h)
		}
	}
	r = request(t, "https://example.test/api")
	if p.AuthorizeRequest(r, []string{"recording-auth:1", "recording-auth:1"}) == nil {
		t.Fatal("accepted duplicate reference")
	}
}

func TestCredentialDeclarationsAreStrict(t *testing.T) {
	for name, item := range map[string]credential{
		"no ref":                {Destinations: []string{"https://example.test"}, Headers: []string{"Authorization"}},
		"unknown destination":   {Ref: "auth", Destinations: []string{"https://foreign.test"}, Headers: []string{"Authorization"}},
		"duplicate destination": {Ref: "auth", Destinations: []string{"https://example.test", "https://EXAMPLE.test:443"}, Headers: []string{"Authorization"}},
		"no headers":            {Ref: "auth", Destinations: []string{"https://example.test"}, Headers: []string{}},
		"host":                  {Ref: "auth", Destinations: []string{"https://example.test"}, Headers: []string{"Host"}},
		"invalid header":        {Ref: "auth", Destinations: []string{"https://example.test"}, Headers: []string{"X-Private\n"}},
		"duplicate headers":     {Ref: "auth", Destinations: []string{"https://example.test"}, Headers: []string{"Authorization", "authorization"}},
	} {
		t.Run(name, func(t *testing.T) {
			doc := source()
			doc.Credentials = []credential{item}
			raw, _ := json.Marshal(doc)
			if _, err := Parse(raw); !errors.Is(err, ErrInvalid) {
				t.Fatal("accepted invalid credential")
			}
		})
	}
}

func TestFrozenAndCurrentIntersection(t *testing.T) {
	frozen := parseDocument(t, source())
	broad := source()
	broad.Targets[0].AllowPaths, broad.Targets[0].ExcludePaths = []string{"/"}, []string{}
	current := parseDocument(t, broad)
	r := request(t, "https://example.test/other")
	if current.AuthorizeRequest(r, nil) != nil || frozen.AuthorizeRequest(r, nil) == nil {
		t.Fatal("old work gained authority")
	}
	narrow := source()
	narrow.Targets[0].ExcludePaths = append(narrow.Targets[0].ExcludePaths, "/api/new-exclusion")
	current = parseDocument(t, narrow)
	r = request(t, "https://example.test/api/new-exclusion")
	if frozen.AuthorizeRequest(r, nil) != nil || current.AuthorizeRequest(r, nil) == nil {
		t.Fatal("narrowing did not block next send")
	}
}

func TestFullOriginGrantPreservesOddFuzzPaths(t *testing.T) {
	doc := source()
	doc.Targets[0].AllowPaths, doc.Targets[0].ExcludePaths = []string{"/"}, []string{}
	p := parseDocument(t, doc)
	for _, path := range []string{"/a%2Fb//../x", "//foreign.test/path", "/%2f%2fforeign.test", "/api/../admin", "/api;v=1"} {
		if err := p.AuthorizeRequest(request(t, "https://example.test"+path), nil); err != nil {
			t.Fatal(path, err)
		}
	}
	if p.AuthorizeRequest(request(t, "https://other.test/api"), nil) == nil {
		t.Fatal("odd-path allowance widened origin")
	}
}

func TestImmutabilityToolsAndConcurrency(t *testing.T) {
	p := parseDocument(t, source())
	if !p.AllowsTool("recon", "inspect_inputs") || p.AllowsTool("recon", "start_campaign") || p.AllowsTool("planner", "delegate_role") || p.AllowsTool("fuzzer", "delegate_role") {
		t.Fatal("role authority mismatch")
	}
	canonical := p.CanonicalJSON()
	canonical[0] = '!'
	q, err := Parse(p.CanonicalJSON())
	if err != nil || string(q.CanonicalJSON()) != string(p.CanonicalJSON()) {
		t.Fatal("canonical serialization is not immutable/idempotent", err)
	}
	if p.RedirectMode() != "same_origin" || (*Policy)(nil).RedirectMode() != "none" {
		t.Fatal("redirect mode")
	}
	r := request(t, "https://example.test/api")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				if p.AuthorizeRequest(r, nil) != nil || !p.AllowsTool("recon", "inspect_inputs") {
					t.Error("concurrent read changed policy")
				}
			}
		})
	}
	wg.Wait()
}

func TestSameOrigin(t *testing.T) {
	base, _ := url.Parse("https://example.test/api")
	for _, tc := range []struct {
		raw     string
		allowed bool
	}{
		{"https://EXAMPLE.test:443/other", true}, {"http://example.test/", false},
		{"https://example.test:8443/", false}, {"https://other.test/", false},
		{"https://user:secret@example.test/", false}, {"https://example.test./", false},
	} {
		u, _ := url.Parse(tc.raw)
		if SameOrigin(base, u) != tc.allowed {
			t.Fatal(tc.raw)
		}
	}
	if SameOrigin(nil, base) {
		t.Fatal("nil origin accepted")
	}
}

func TestMalformedConstructedRequests(t *testing.T) {
	p := parseDocument(t, source())
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.URL = nil },
		func(r *http.Request) { r.URL.Opaque = "//example.test/api" },
		func(r *http.Request) { r.URL.User = url.User("private") },
		func(r *http.Request) { r.RequestURI = "/api" },
		func(r *http.Request) { r.URL.RawQuery = "secret\r\nx" },
		func(r *http.Request) { r.URL.RawPath = "/api%zz" },
		func(r *http.Request) { r.URL.Path = "relative" },
		func(r *http.Request) { r.URL.Path = "/api\\x" },
	} {
		r := request(t, "https://example.test/api")
		edit(r)
		if !errors.Is(p.AuthorizeRequest(r, nil), ErrDenied) {
			t.Fatal("accepted malformed request")
		}
	}
	if p.AuthorizeRequest(nil, nil) == nil || (*Policy)(nil).AuthorizeRequest(request(t, "https://example.test/api"), nil) == nil {
		t.Fatal("nil policy/request granted authority")
	}
}
