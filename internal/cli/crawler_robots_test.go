package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

func TestCrawlStopsWhenRobotsPolicyIsTemporarilyUnavailable(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var pages atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/robots.txt" {
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(status)
					return
				}
				pages.Add(1)
			}))
			defer target.Close()
			svc, _ := newCrawlService(t, "")
			job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, RPS: 100})
			if err != nil {
				t.Fatal(err)
			}
			done := awaitCrawl(t, svc, job.ID)
			if pages.Load() != 0 || done.Status != model.CrawlFailed || !done.Partial {
				t.Fatalf("robots HTTP %d: crawl status=%s, page requests=%d", status, done.Status, pages.Load())
			}
		})
	}
}

// Run through the actual composition root so both proxy and fetch limits are tested.
func TestCrawlRobotsBudgetIndependentOfPageLimit(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(fmt.Sprint(oversized), func(t *testing.T) {
			padding := 600 << 10
			if oversized {
				padding = (1 << 20) + 1
			}
			robots := "User-agent: *\n#" + strings.Repeat("x", padding) + "\nDisallow: /private\n"
			var pages, private atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/robots.txt" {
					_, _ = fmt.Fprint(w, robots)
					return
				}
				pages.Add(1)
				if r.URL.Path == "/private" {
					private.Add(1)
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, `<a href="/private">private</a><a href="/public">public</a>`)
			}))
			defer srv.Close()
			svc, _ := newCrawlService(t, "")
			job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: srv.URL, MaxBodyBytes: 1024, MaxRequests: 10, RPS: 1000})
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			if private.Load() != 0 {
				t.Fatal("robots prohibition bypassed")
			}
			if oversized {
				if job.Status != model.CrawlFailed || pages.Load() != 0 {
					t.Fatal("partial robots policy permitted crawling", job.Status, pages.Load())
				}
			} else if job.Status != model.CrawlFinished || pages.Load() != 2 || job.Partial {
				t.Fatal("complete robots policy lost", job.Status, pages.Load(), job.Partial)
			}
		})
	}
}

func TestBrowserCrawlRobotsExceptionOnlyAppliesToPolicyLoad(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	for _, prefix := range []string{"/app", "/"} {
		t.Run(prefix, func(t *testing.T) {
			var policyReads, pageReads, pagePosts atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/robots.txt":
					if r.Method == http.MethodGet && r.Header.Get("Authorization") == "" {
						policyReads.Add(1)
						_, _ = fmt.Fprint(w, "User-agent: *\nDisallow: /private\n")
						return
					}
					if r.Header.Get("Authorization") != "Bearer test" {
						t.Error("ordinary request lost crawl authorization")
					}
					if r.Method == http.MethodPost {
						pagePosts.Add(1)
					} else {
						pageReads.Add(1)
					}
					_, _ = fmt.Fprint(w, strings.Repeat("x", 2048))
				case "/app/":
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprint(w, `<script>fetch('/robots.txt'); fetch('/robots.txt',{method:'POST',body:'test'});</script>`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer site.Close()
			svc, recordings := newCrawlService(t, *testChrome)
			job, err := svc.Start(context.Background(), model.CrawlConfig{
				TargetURL: site.URL + "/app/", Mode: "browser", PathPrefix: prefix, RPS: 100,
				MaxBodyBytes: 1024, BrowserWaitMS: 600, AllowedMethods: []string{"GET", "POST"},
				Headers: map[string][]string{"Authorization": {"Bearer test"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			var wanted int32
			if prefix == "/" {
				wanted = 1
			}
			if job.Status != model.CrawlFinished || policyReads.Load() != 1 || pageReads.Load() != wanted || pagePosts.Load() != wanted {
				t.Fatalf("status=%s policy=%d reads=%d posts=%d", job.Status, policyReads.Load(), pageReads.Load(), pagePosts.Load())
			}
			recordings.mu.Lock()
			defer recordings.mu.Unlock()
			methods := map[string]int32{}
			for _, session := range recordings.sessions {
				if session.Target.Path == "/robots.txt" {
					for _, ex := range session.Entries {
						methods[ex.Request.Method]++
						if !ex.Response.BodyTruncated {
							t.Error("ordinary robots response exceeded the page budget without truncation")
						}
					}
				}
			}
			if methods[http.MethodGet] != wanted || methods[http.MethodPost] != wanted {
				t.Fatalf("unexpected robots recordings: %v", methods)
			}
		})
	}
}

func TestCrawlKeepsTargetCookiesSeparateFromRobotsAndAuxiliaryResponses(t *testing.T) {
	for _, mode := range []string{"http", "browser"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "browser" && *testChrome == "" {
				t.Skip("pass -test.chrome to run the real browser integration")
			}
			var auxiliaryScriptRan atomic.Bool
			auxiliary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "session", Value: "auxiliary", Path: "/"})
				if r.URL.Path == "/robots.txt" {
					_, _ = fmt.Fprint(w, "User-agent: *\nAllow: /app/\n")
					return
				}
				if r.URL.Path == "/app/script-ran" {
					auxiliaryScriptRan.Store(true)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Clear-Site-Data", `"cookies"`)
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprintf(w, `<script>
					try { document.cookie = 'session=script; path=/'; } catch {}
					fetch('http://%s' + '/app/' + 'script-ran', {mode: 'no-cors'});
				</script>`, r.Host)
			}))
			defer auxiliary.Close()
			var checked atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/robots.txt" {
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "policy", Path: "/"})
					_, _ = fmt.Fprint(w, "User-agent: *\nAllow: /app/\n")
					return
				}
				if c, _ := r.Cookie("session"); c == nil || c.Value != "configured" {
					t.Error("the target did not receive the configured session")
				}
				if r.URL.Path == "/app/check" {
					checked.Add(1)
					_, _ = fmt.Fprint(w, "checked")
					return
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprintf(w, `<a href="%s/app/aux">auxiliary</a><a href="/app/check">check session</a>`, auxiliary.URL)
			}))
			defer target.Close()
			svc, recordings := newCrawlService(t, *testChrome)
			job, err := svc.Start(context.Background(), model.CrawlConfig{Mode: mode, TargetURL: target.URL + "/app/", PathPrefix: "/app",
				ScopeOrigins: []string{auxiliary.URL}, Cookies: map[string]string{"session": "configured"}, RPS: 100, BrowserWaitMS: 400})
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			if job.Status != model.CrawlFinished || job.Stats.Errors != 0 || checked.Load() != 1 {
				t.Fatalf("unexpected crawl result: %+v", job)
			}
			if mode == "browser" && !auxiliaryScriptRan.Load() {
				t.Fatal("the auxiliary page could not execute JavaScript")
			}
			recordings.mu.Lock()
			defer recordings.mu.Unlock()
			for _, session := range recordings.sessions {
				if session.Target.Path == "/app/aux" && http.Header(session.Entries[0].Response.Headers).Get("Set-Cookie") == "session=auxiliary; Path=/" {
					return
				}
			}
			t.Fatal("auxiliary Set-Cookie disappeared from the recorded response")
		})
	}
}

func TestBrowserCrawlAuxiliaryCannotBorrowTargetCredentials(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var targetURL atomic.Pointer[string]
	var auxiliaryResult atomic.Pointer[string]
	auxiliary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/redirect" {
			http.Redirect(w, r, *targetURL.Load()+"/app/private?auxiliary-redirect=1", http.StatusFound)
			return
		}
		if r.URL.Query().Has("result") {
			result := r.URL.Query().Get("result")
			auxiliaryResult.Store(&result)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<script>
			fetch(%q).then(response => response.text())
				.then(text => fetch('?result=' + encodeURIComponent(text), {mode: 'no-cors'}));
		</script>`, *targetURL.Load()+"/app/private")
	}))
	defer auxiliary.Close()
	var primaryRequest atomic.Bool
	var redirectRequest atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authenticated := r.Header.Get("Authorization") == "Bearer test" && r.Header.Get("X-Api-Key") == "test"
		if r.URL.Path == "/app/private" {
			if r.URL.Query().Has("auxiliary-redirect") {
				redirectRequest.Store(true)
				if authenticated || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
					t.Error("an auxiliary redirect borrowed target credentials")
				}
			}
			w.Header().Set("Access-Control-Allow-Origin", "*")
			if authenticated {
				if r.URL.Query().Has("primary") {
					primaryRequest.Store(true)
				}
				_, _ = fmt.Fprint(w, "protected")
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = fmt.Fprint(w, "unauthorized")
			}
			return
		}
		if !authenticated {
			t.Error("controlled navigation lost configured credentials")
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<a href="%s/app/aux">auxiliary</a><a href="%s/app/redirect">redirect</a><script>fetch('/app/private?primary=1')</script>`, auxiliary.URL, auxiliary.URL)
	}))
	defer target.Close()
	targetURL.Store(&target.URL)
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	job, err := svc.Start(context.Background(), model.CrawlConfig{
		Mode: "browser", TargetURL: target.URL + "/app/", PathPrefix: "/app", ScopeOrigins: []string{auxiliary.URL},
		Headers: map[string][]string{"Authorization": {"Bearer test"}, "X-Api-Key": {"test"}},
		RPS:     100, BrowserWaitMS: 500, RespectRobots: &robots,
	})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFinished || !primaryRequest.Load() || !redirectRequest.Load() {
		t.Fatalf("primary browser requests did not complete with configured credentials: %+v", job)
	}
	if result := auxiliaryResult.Load(); result == nil || *result != "unauthorized" {
		t.Fatal("auxiliary script did not receive the unauthenticated response", result)
	}
}

func TestBrowserCrawlAuxiliaryNavigationCannotChangeTargetSession(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var targetURL atomic.Pointer[string]
	auxiliary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<script>location.replace(%q)</script>", *targetURL.Load()+"/app/public-cookie")
	}))
	defer auxiliary.Close()
	auxiliaryOrigin := strings.Replace(auxiliary.URL, "127.0.0.1", "localhost", 1)
	var publicRequest, originalSession atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/app/public-cookie":
			publicRequest.Store(r.Header.Get("Cookie") == "" && r.Header.Get("Authorization") == "")
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "public", Path: "/"})
			w.Header().Set("Clear-Site-Data", `"cookies"`)
			_, _ = fmt.Fprint(w, "public")
		case "/app/check":
			c, err := r.Cookie("session")
			originalSession.Store(err == nil && c.Value == "configured")
			_, _ = fmt.Fprint(w, "checked")
		default:
			_, _ = fmt.Fprintf(w, `<a href="%s/app/aux">auxiliary</a><a href="/app/check">check</a>`, auxiliaryOrigin)
		}
	}))
	defer target.Close()
	targetURL.Store(&target.URL)
	svc, recordings := newCrawlService(t, *testChrome)
	robots := false
	job, err := svc.Start(context.Background(), model.CrawlConfig{
		Mode: "browser", TargetURL: target.URL + "/app/", PathPrefix: "/app", ScopeOrigins: []string{auxiliaryOrigin},
		Cookies: map[string]string{"session": "configured"}, RPS: 100, BrowserWaitMS: 700, RespectRobots: &robots,
	})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFinished || !publicRequest.Load() || !originalSession.Load() {
		t.Fatalf("auxiliary navigation changed the configured session: %+v", job)
	}
	recordings.mu.Lock()
	defer recordings.mu.Unlock()
	for _, session := range recordings.sessions {
		if session.Target.Path == "/app/public-cookie" {
			headers := http.Header(session.Entries[0].Response.Headers)
			if headers.Get("Set-Cookie") != "session=public; Path=/" || headers.Get("Clear-Site-Data") != `"cookies"` {
				t.Fatal("original session-changing response headers were not recorded")
			}
			return
		}
	}
	t.Fatal("public response was not recorded")
}
