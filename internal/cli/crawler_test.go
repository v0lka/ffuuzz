package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/crawler"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/store"
	"github.com/rs/zerolog"
)

var testChrome = flag.String("test.chrome", "", "optional Chrome executable for browser integration tests")

type crawlTestLog struct{ t *testing.T }

func (w crawlTestLog) Write(p []byte) (int, error) { w.t.Log(string(p)); return len(p), nil }

type memoryCrawlJobs struct {
	mu   sync.Mutex
	jobs map[string]model.CrawlJob
}

func (m *memoryCrawlJobs) Create(_ context.Context, j model.CrawlJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[j.ID] = copyCrawlJob(j)
	return nil
}
func (m *memoryCrawlJobs) Update(_ context.Context, j model.CrawlJob) error {
	return m.Create(context.Background(), j)
}
func (m *memoryCrawlJobs) GetByID(_ context.Context, id string) (*model.CrawlJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, nil
	}
	j = copyCrawlJob(j)
	return &j, nil
}
func (m *memoryCrawlJobs) RecoverInterrupted(context.Context) error { return nil }
func copyCrawlJob(j model.CrawlJob) model.CrawlJob {
	b, _ := json.Marshal(j)
	var copy model.CrawlJob
	_ = json.Unmarshal(b, &copy)
	return copy
}

type memoryCrawlRecordings struct {
	mu       sync.Mutex
	sessions map[string]model.RecordingSession
}

func (m *memoryCrawlRecordings) AppendCrawlSession(_ context.Context, _ string, s model.RecordingSession) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(s)
	var copy model.RecordingSession
	_ = json.Unmarshal(b, &copy)
	for id, existing := range m.sessions {
		if existing.Target == s.Target {
			existing.Entries = append(existing.Entries, copy.Entries...)
			existing.EntryCount = len(existing.Entries)
			m.sessions[id] = existing
			return id, nil
		}
	}
	m.sessions[s.ID] = copy
	return s.ID, nil
}

func newCrawlService(t *testing.T, chrome string) (*crawler.Service, *memoryCrawlRecordings) {
	t.Helper()
	cs, err := store.NewCertStore(config.CertCacheConfig{MemoryOnly: true}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	jobs := &memoryCrawlJobs{jobs: make(map[string]model.CrawlJob)}
	recordings := &memoryCrawlRecordings{sessions: make(map[string]model.RecordingSession)}
	logger := zerolog.New(crawlTestLog{t})
	svc := crawler.New(jobs, recordings, crawlProxyFactory(cs, true, logger), chrome, logger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return svc, recordings
}

func awaitCrawl(t *testing.T, s *crawler.Service, id string) *model.CrawlJob {
	t.Helper()
	deadline := time.After(30 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		j, err := s.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j != nil && (j.Status == model.CrawlFinished || j.Status == model.CrawlStopped || j.Status == model.CrawlFailed) {
			return j
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("crawl did not terminate")
			return nil
		}
	}
}

func TestHTTPCrawlRedirectDepthAndOrdinaryLinks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		depth int
		root  string
	}{
		{"redirect body counts as a link", 1, "redirect"},
		{"redirect chain discovers a shorter route", 2, "links"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var shared, leaf atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				switch req.URL.Path {
				case "/redirect":
					w.Header().Set("Location", "/landing")
					w.WriteHeader(http.StatusFound)
					_, _ = fmt.Fprint(w, `<a href="/shared">shared</a>`)
				case "/links":
					_, _ = fmt.Fprint(w, `<a href="/ordinary">ordinary</a><a href="/hop1">redirect</a>`)
				case "/ordinary":
					_, _ = fmt.Fprint(w, `<a href="/shared">shared</a>`)
				case "/hop1":
					http.Redirect(w, req, "/hop2", http.StatusFound)
				case "/hop2":
					http.Redirect(w, req, "/shared", http.StatusFound)
				case "/shared":
					shared.Add(1)
					_, _ = fmt.Fprint(w, `<a href="/leaf">leaf</a>`)
				case "/leaf":
					leaf.Add(1)
				}
			}))
			defer target.Close()
			svc, _ := newCrawlService(t, "")
			robots := false
			job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/" + tc.root, MaxDepth: &tc.depth, RespectRobots: &robots, RPS: 100})
			if err != nil {
				t.Fatal(err)
			}
			done := awaitCrawl(t, svc, job.ID)
			if done.Status != model.CrawlFinished || shared.Load() != 1 || leaf.Load() != int32(tc.depth-1) {
				t.Fatalf("status=%s, shared=%d, leaf=%d", done.Status, shared.Load(), leaf.Load())
			}
		})
	}
}

func TestHTTPCrawlLoginScopeRobotsEscapesAndReplay(t *testing.T) {
	var outside atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outside.Add(1) }))
	defer foreign.Close()
	var mu sync.Mutex
	hits := map[string]int{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.RequestURI]++
		mu.Unlock()
		if r.URL.Path == "/robots.txt" {
			_, _ = fmt.Fprint(w, "User-agent: *\nDisallow: /app/secret\n")
			return
		}
		if r.URL.Path == "/app/login" {
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || string(b) != "user=test&pass=test" {
				w.WriteHeader(400)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "ok", Path: "/app"})
			w.WriteHeader(204)
			return
		}
		cookie, err := r.Cookie("session")
		if err != nil || cookie.Value != "ok" || r.Header.Get("Authorization") != "Bearer test" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/app/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<a href="a%%2Fb?x=1&x=2">a</a><a href="a%%2Fb?x=1&x=2">dup</a><a href="/app/secret">secret</a><a href="/application">sibling</a><a href="/app/../outside">dot</a><a href="redirect">redirect</a><a href="%s">foreign</a><form action="search"><input name="q" value="one"><input name="q" value="two"></form><script src="app.js"></script>`, foreign.URL)
			_, _ = fmt.Fprintf(w, `<a href="http://fixture:password@%s/app/userinfo">credentials</a><a href="redirect-userinfo">redirect with credentials</a>`, r.Host)
		case "/app/redirect":
			http.Redirect(w, r, foreign.URL, http.StatusFound)
		case "/app/redirect-userinfo":
			http.Redirect(w, r, "http://fixture:password@"+r.Host+"/app/userinfo-redirect", http.StatusFound)
		case "/app/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = fmt.Fprint(w, `fetch('/app/from-js')`)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<a href="/app/">back</a>`)
		}
	}))
	defer target.Close()
	svc, recordings := newCrawlService(t, "")
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/app/", PathPrefix: "/app", RPS: 100, MaxRequests: 50, Headers: map[string][]string{"Authorization": {"Bearer test"}}, Login: []model.CrawlLoginStep{{URL: target.URL + "/app/login", Method: "POST", BodyB64: base64.StdEncoding.EncodeToString([]byte("user=test&pass=test")), Headers: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}, ExpectStatus: 204}}})
	if err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	if j.Status != model.CrawlFinished || j.Stats.Errors != 0 {
		t.Fatalf("%+v", j)
	}
	mu.Lock()
	defer mu.Unlock()
	if outside.Load() != 0 || hits["/app/secret"] != 0 || hits["/application"] != 0 || hits["/outside"] != 0 || hits["/app/a%2Fb?x=1&x=2"] != 1 || hits["/app/search?q=one&q=two"] != 1 || hits["/app/from-js"] != 1 {
		t.Fatalf("scope/discovery: %v outside=%d", hits, outside.Load())
	}
	if hits["/app/userinfo"] != 0 || hits["/app/redirect-userinfo"] != 1 || hits["/app/userinfo-redirect"] != 0 {
		t.Fatalf("discovery followed a URL with credentials: %v", hits)
	}
	recordings.mu.Lock()
	var seed model.RecordingSession
	for _, s := range recordings.sessions {
		if s.Target.Path == "/app/a%2Fb" {
			seed = s
			break
		}
	}
	recordings.mu.Unlock()
	if len(seed.Entries) != 2 || seed.Entries[0].Request.Path != "/app/login" || seed.Entries[1].Request.Query != "x=1&x=2" {
		t.Fatalf("invalid seed %+v", seed)
	}
	// Release the hit-map lock before replaying through the real session replayer.
	mu.Unlock()
	rep := replayer.New(&http.Client{Timeout: time.Second}, zerolog.Nop())
	wc := replayer.NewWorkerContext(time.Second, zerolog.Nop())
	results, replayErr := rep.ReplaySession(context.Background(), seed, target.URL, wc, nil)
	mu.Lock()
	if replayErr != nil || len(results) != 2 || results[1].Err != nil || results[1].StatusCode != 200 {
		t.Fatalf("crawl seed cannot replay: %+v", results)
	}
}

func TestHTTPCrawlReportsActualLinkCutoff(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprintf("overflow=%t", overflow), func(t *testing.T) {
			var last atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/":
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprint(w, strings.Repeat(`<a href="/duplicate">duplicate</a>`, 10000))
					if overflow {
						_, _ = fmt.Fprint(w, `<a href="/last">last</a>`)
					}
				case "/last":
					last.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer target.Close()
			svc, _ := newCrawlService(t, "")
			robots := false
			j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, RespectRobots: &robots, RPS: 100, MaxRequests: 20})
			if err != nil {
				t.Fatal(err)
			}
			j = awaitCrawl(t, svc, j.ID)
			if j.Status != model.CrawlFinished || j.Partial != overflow || j.Stats.Visited != 2 || last.Load() != 0 {
				t.Fatalf("unexpected discovery status: %+v, last=%d", j, last.Load())
			}
		})
	}
}

func TestBrowserCrawlCountsProxyDocumentErrors(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	for _, scenario := range []string{"upstream unavailable", "blocked redirect", "target error"} {
		t.Run(scenario, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/app/" {
					t.Error("out-of-scope path reached the target")
				}
				if scenario == "blocked redirect" {
					http.Redirect(w, r, "/outside", http.StatusFound)
				} else {
					w.Header().Set("X-FFUUZZ-Crawl-Upstream-Error", "1")
					http.Error(w, "target error", http.StatusBadGateway)
				}
			}))
			defer target.Close()
			if scenario == "upstream unavailable" {
				target.Close()
			}
			svc, _ := newCrawlService(t, *testChrome)
			robots := false
			depth := 0
			job, err := svc.Start(context.Background(), model.CrawlConfig{Mode: "browser", TargetURL: target.URL + "/app/", PathPrefix: "/app", RespectRobots: &robots, MaxDepth: &depth, RPS: 100, BrowserWaitMS: 100})
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			if scenario == "target error" {
				if job.Partial || job.Stats.Errors != 0 || job.Stats.Visited != 1 || job.Stats.Recorded != 1 {
					t.Fatalf("genuine target error was not recorded as a response: %+v", job)
				}
			} else if !job.Partial || job.Stats.Errors != 1 || job.Stats.Visited != 0 {
				t.Fatalf("proxy error looked like a visited page: %+v", job)
			}
		})
	}
}

func TestCrawlReportsProxyCleanupTimeoutSeparately(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer proxy.Close()
	jobs := &memoryCrawlJobs{jobs: map[string]model.CrawlJob{}}
	svc := crawler.New(jobs, nil, func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*crawler.ProxyEndpoint, error) {
		return &crawler.ProxyEndpoint{URL: proxy.URL, Close: func(context.Context) error { return context.DeadlineExceeded }}, nil
	}, "", zerolog.Nop())
	defer func() { _ = svc.Close(context.Background()) }()
	robots := false
	job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test/", RespectRobots: &robots})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFailed || !job.Partial || job.Stats.Visited != 1 || strings.Join(job.Messages, ";") != "crawl proxy cleanup timed out" {
		t.Fatalf("unexpected cleanup outcome: %+v", job)
	}
}

func TestCrawlLimitAndRPSIncludeAllRequests(t *testing.T) {
	var mu sync.Mutex
	var timestamps []time.Time
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		timestamps = append(timestamps, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<a href="/1">1</a><a href="/2">2</a><a href="/3">3</a>`)
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, "")
	robots := false
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, RespectRobots: &robots, MaxRequests: 3, RPS: 10})
	if err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	mu.Lock()
	defer mu.Unlock()
	if len(timestamps) != 3 || j.Stats.Requests != 3 || !j.Partial || j.Status != model.CrawlFinished {
		t.Fatalf("%+v count=%d", j, len(timestamps))
	}
	for i := 1; i < len(timestamps); i++ {
		if timestamps[i].Sub(timestamps[i-1]) < 75*time.Millisecond {
			t.Fatal("RPS bypassed")
		}
	}
}

func TestCrawlStopCancelsInFlightRequest(t *testing.T) {
	started := make(chan struct{}, 1)
	done := make(chan struct{}, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
		done <- struct{}{}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, "")
	robots := false
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, RespectRobots: &robots})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("not started")
	}
	if _, err := svc.Stop(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	if j.Status != model.CrawlStopped {
		t.Fatalf("%+v", j)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request not cancelled")
	}
}

func TestCrawlRPSQueueDoesNotConsumeHTTPTimeout(t *testing.T) {
	var requests atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/" {
			_, _ = fmt.Fprint(w, `<a href="/next">next</a>`)
		} else {
			_, _ = fmt.Fprint(w, "ok")
		}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, "")
	robots := false
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, RespectRobots: &robots, RPS: 2, MaxRequests: 3, RequestTimeoutMS: 100})
	if err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	if j.Status != model.CrawlFinished || j.Stats.Errors != 0 || requests.Load() != 2 {
		t.Fatalf("queue caused request timeout: %+v requests=%d", j, requests.Load())
	}
}

func TestBrowserCrawlRPSQueueDoesNotConsumeHTTPTimeout(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var resources atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<html><head><link rel="stylesheet" href="/style.css"><script src="/script.js"></script></head><body>ready</body></html>`)
		case "/style.css":
			resources.Add(1)
			w.Header().Set("Content-Type", "text/css")
			_, _ = fmt.Fprint(w, "body { color: black; }")
		case "/script.js":
			resources.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = fmt.Fprint(w, "window.crawlReady = true;")
		}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	depth := 0
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, Mode: "browser", RespectRobots: &robots, MaxDepth: &depth, RPS: 2, MaxRequests: 10, RequestTimeoutMS: 100, BrowserWaitMS: 50, DurationSec: 20})
	if err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	if j.Status != model.CrawlFinished || j.Stats.Errors != 0 || j.Stats.Visited != 1 || resources.Load() != 2 {
		t.Fatalf("browser queue caused request timeout: %+v resources=%d", j, resources.Load())
	}
}

func TestBrowserCrawlCapturesSPAAndUsesGate(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var foreignHits atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignHits.Add(1) }))
	defer foreign.Close()
	var dataHits, detailHits, postHits, beyondLimitHits atomic.Int64
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/login" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "ok", Path: "/app", Secure: true})
			http.SetCookie(w, &http.Cookie{Name: "stale", Value: "", Path: "/", MaxAge: -1})
			w.WriteHeader(204)
			return
		}
		cookie, err := r.Cookie("session")
		if _, staleErr := r.Cookie("stale"); staleErr == nil {
			w.WriteHeader(401)
			return
		}
		if err != nil || cookie.Value != "ok" || r.Header.Get("Authorization") != "Bearer test" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/app/data":
			dataHits.Add(1)
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "/app/details":
			detailHits.Add(1)
			_, _ = fmt.Fprint(w, `{"detail":true}`)
		case "/app/beyond-limit":
			beyondLimitHits.Add(1)
		case "/app/post":
			b, _ := io.ReadAll(r.Body)
			if r.Method == "POST" && string(b) == "binary-data" {
				postHits.Add(1)
			}
			w.WriteHeader(204)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><body><script>
				Object.defineProperty(document.documentElement, 'outerHTML', {get() {
					return {slice() {return 'x'.repeat(2 * 1024 * 1024);}};
				}});
				addEventListener('hashchange',()=>{if(location.hash==='#/detail'){fetch('/app/details');}});
				setTimeout(()=>{
					fetch('/app/data');fetch('/app/post',{method:'POST',body:'binary-data'});fetch('%s/outside');
					const a=document.createElement('a');a.href='#/detail';a.innerText='dynamic';
					const late=document.createElement('a');late.href='/app/beyond-limit';
					document.body.append(a,'🦝'.repeat(1500),late);
					if(location.hash==='#/detail'){fetch('/app/details');}
				},30);
			</script></body></html>`, foreign.URL)
		}
	}))
	defer target.Close()
	svc, recordings := newCrawlService(t, *testChrome)
	robots := false
	depth := 1
	j, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/app/", Mode: "browser", PathPrefix: "/app", RespectRobots: &robots, MaxDepth: &depth, MaxRequests: 30, MaxBodyBytes: 4096, RPS: 100, BrowserWaitMS: 500, Headers: map[string][]string{"Authorization": {"Bearer test"}}, Cookies: map[string]string{"stale": "old"}, AllowedMethods: []string{"GET", "HEAD", "POST"}, Login: []model.CrawlLoginStep{{URL: target.URL + "/app/login", Method: "POST", ExpectStatus: 204}}})
	if err != nil {
		t.Fatal(err)
	}
	j = awaitCrawl(t, svc, j.ID)
	if j.Status != model.CrawlFinished || dataHits.Load() == 0 || detailHits.Load() == 0 || postHits.Load() == 0 || foreignHits.Load() != 0 {
		t.Fatalf("%+v data=%d detail=%d post=%d foreign=%d", j, dataHits.Load(), detailHits.Load(), postHits.Load(), foreignHits.Load())
	}
	if !j.Partial || beyondLimitHits.Load() != 0 {
		t.Fatalf("browser snapshot did not enforce the HTML byte limit: %+v beyond-limit=%d", j, beyondLimitHits.Load())
	}
	recordings.mu.Lock()
	defer recordings.mu.Unlock()
	found := false
	for _, s := range recordings.sessions {
		if s.Target.Path == "/app/post" {
			last := s.Entries[len(s.Entries)-1]
			b, _ := base64.StdEncoding.DecodeString(last.Request.BodyB64)
			if string(b) != "binary-data" || !strings.HasPrefix(s.Target.Scheme, "https") {
				t.Fatal("lost browser request bytes")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("SPA POST was not recorded")
	}
}
