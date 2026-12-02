package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Exercise browser-owned CSRF, DOM events, token storage and delayed SPA hydration.
func TestBrowserWorkflowFormLoginAndDelayedSPA(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var foreignHits, outsideHits, tokenHits, dataHits, detailHits atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreignHits.Add(1) }))
	defer foreign.Close()
	secret := `test');window.unexpectedCode=true;//`
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/app/login":
			http.SetCookie(w, &http.Cookie{Name: "challenge", Value: "nonce", Path: "/app", HttpOnly: true})
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<form id="login"><input id="user"><input id="password" type="password"><input id="csrf" type="hidden" value="nonce"><button>Login</button></form><button id="discover" style="display:none">Discover</button><script>
			let user='', password=''; document.querySelector('#user').addEventListener('input',e=>user=e.target.value); document.querySelector('#password').addEventListener('change',e=>password=e.target.value);
			document.querySelector('#login').onsubmit=async e=>{e.preventDefault(); const r=await fetch('/app/token',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded','X-CSRF':document.querySelector('#csrf').value},body:new URLSearchParams({user,password})}); if(!r.ok || window.unexpectedCode)return; const v=await r.json();localStorage.setItem('access',v.access);let ok=document.createElement('div');ok.id='authenticated';ok.innerText='ready';document.body.appendChild(ok);document.querySelector('#discover').style.display='block';};
			document.querySelector('#discover').onclick=()=>fetch('/app/details',{headers:{Authorization:localStorage.getItem('access')}});
			</script>`)
		case "/app/token":
			_ = req.ParseForm()
			cookie, err := req.Cookie("challenge")
			if req.Method != "POST" || err != nil || cookie.Value != "nonce" || req.Header.Get("X-CSRF") != "nonce" || req.Form.Get("user") != "student" || req.Form.Get("password") != secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			tokenHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"access":"Bearer browser-only-token"}`)
		case "/app/api", "/app/details":
			if req.Header.Get("Authorization") != "Bearer browser-only-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if req.URL.Path == "/app/api" {
				dataHits.Add(1)
			} else {
				detailHits.Add(1)
			}
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "/app/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<script>addEventListener('hashchange',()=>fetch('/app/details',{headers:{Authorization:localStorage.getItem('access')}}));setTimeout(async()=>{await fetch('/app/api',{headers:{Authorization:localStorage.getItem('access')}});fetch(%q);fetch('/outside');let a=document.createElement('a');a.href='#/details';a.innerText='detail';document.body.appendChild(a);let ready=document.createElement('div');ready.id='app-ready';ready.innerText='mounted';document.body.appendChild(ready);if(location.hash)fetch('/app/details',{headers:{Authorization:localStorage.getItem('access')}});},700);</script>`, foreign.URL)
		case "/outside":
			outsideHits.Add(1)
		}
	}))
	defer target.Close()
	svc, recordings := newCrawlService(t, *testChrome)
	robots, depth := false, 1
	job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/app/", Mode: "browser", PathPrefix: "/app", RespectRobots: &robots, MaxDepth: &depth, MaxRequests: 30, RPS: 100, BrowserWaitMS: 20, BrowserReadySelector: "#app-ready", BrowserStepTimeoutMS: 3000, AllowedMethods: []string{"GET", "HEAD", "POST"}, BrowserSteps: []model.CrawlBrowserStep{
		{Action: "navigate", URL: target.URL + "/app/login"}, {Action: "fill", Selector: "#user", Value: "student"}, {Action: "fill", Selector: "#password", Value: secret}, {Action: "click", Selector: "#login button"}, {Action: "wait_visible", Selector: "#authenticated"}, {Action: "click", Selector: "#discover"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFinished || job.Stats.Errors != 0 || job.Stats.Visited != 2 || tokenHits.Load() != 1 || dataHits.Load() < 1 || detailHits.Load() < 2 || foreignHits.Load() != 0 || outsideHits.Load() != 0 {
		t.Fatalf("browser workflow: %+v token=%d data=%d details=%d foreign=%d outside=%d", job, tokenHits.Load(), dataHits.Load(), detailHits.Load(), foreignHits.Load(), outsideHits.Load())
	}
	public, _ := json.Marshal(job)
	if strings.Contains(string(public), secret) || strings.Contains(string(public), "browser-only-token") || strings.Contains(string(public), "#password") {
		t.Fatal("browser setup leaked into public status")
	}
	// Captured requests remain ordinary recordings with their original body bytes.
	recordings.mu.Lock()
	defer recordings.mu.Unlock()
	found := false
	for _, session := range recordings.sessions {
		for _, ex := range session.Entries {
			if ex.Request.Path == "/app/token" {
				body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
				found = strings.Contains(string(body), "user=student") && ex.Response.Status == 200
			}
		}
	}
	if !found {
		t.Fatal("browser login exchange not captured")
	}
}

// Browser steps cannot bypass method/request limits or disclose selector failures.
func TestBrowserWorkflowPoliciesAndBoundedWaits(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	for _, mode := range []string{"method", "budget", "ready_timeout"} {
		t.Run(mode, func(t *testing.T) {
			var posts, hits atomic.Int64
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				hits.Add(1)
				if req.Method == "POST" {
					posts.Add(1)
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, `<button id="send" onclick="fetch('/app/post',{method:'POST'})">Send</button>`)
			}))
			defer target.Close()
			svc, _ := newCrawlService(t, *testChrome)
			robots, depth := false, 0
			cfg := model.CrawlConfig{TargetURL: target.URL + "/app/", Mode: "browser", PathPrefix: "/app", RespectRobots: &robots, MaxDepth: &depth, RPS: 100, BrowserWaitMS: 20, BrowserStepTimeoutMS: 200}
			if mode == "ready_timeout" {
				cfg.BrowserReadySelector = "#private-missing-selector"
			} else {
				cfg.BrowserSteps = []model.CrawlBrowserStep{{Action: "navigate", URL: cfg.TargetURL}, {Action: "click", Selector: "#send"}, {Action: "wait_visible", Selector: "#private-missing-selector"}}
			}
			if mode == "budget" {
				cfg.AllowedMethods = []string{"GET", "POST"}
				cfg.MaxRequests = 1
			}
			job, err := svc.Start(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			job = awaitCrawl(t, svc, job.ID)
			public, _ := json.Marshal(job)
			if !job.Partial || posts.Load() != 0 || strings.Contains(string(public), "private-missing-selector") {
				t.Fatalf("policy bypass: %+v posts=%d", job, posts.Load())
			}
			if mode == "budget" && (job.Status != model.CrawlFinished || job.Stats.Requests != 1 || hits.Load() != 1) {
				t.Fatalf("setup budget: %+v hits=%d", job, hits.Load())
			}
			if mode == "method" && job.Status != model.CrawlFailed {
				t.Fatalf("failed setup silently accepted: %+v", job)
			}
			if mode == "ready_timeout" && (job.Status != model.CrawlFinished || job.Stats.Errors == 0) {
				t.Fatalf("readiness failure not marked partial: %+v", job)
			}
		})
	}
}

// Stop interrupts a DOM wait without waiting for its configured timeout.
func TestBrowserWorkflowStopDuringSetup(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	started := make(chan struct{}, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<body>waiting</body>")
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL, Mode: "browser", RespectRobots: &robots, BrowserStepTimeoutMS: 120000, BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: target.URL}, {Action: "wait_visible", Selector: "#never"}}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}
	before := time.Now()
	if _, err := svc.Stop(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlStopped || time.Since(before) > 5*time.Second {
		t.Fatalf("setup not canceled: %+v", job)
	}
}

// A deleted narrow cookie must not reappear merely because the root value matches.
func TestBrowserLoginCookieTransferKeepsExactScope(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var duplicate, probes atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/app/login1":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "same", Path: "/app"})
			w.WriteHeader(204)
		case "/app/login2":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "", Path: "/app", MaxAge: -1})
			w.WriteHeader(204)
		case "/app/probe":
			n := 0
			for _, c := range req.Cookies() {
				if c.Name == "session" {
					n++
				}
			}
			if n != 1 {
				duplicate.Add(1)
			}
			probes.Add(1)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<script>fetch('/app/probe').then(()=>{let x=document.createElement('div');x.id='ready';x.innerText='ok';document.body.appendChild(x)})</script>`)
		}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots, depth := false, 0
	job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/app/", Mode: "browser", RespectRobots: &robots, MaxDepth: &depth, RPS: 100, BrowserWaitMS: 20, BrowserReadySelector: "#ready", Cookies: map[string]string{"session": "same"}, Login: []model.CrawlLoginStep{{URL: target.URL + "/app/login1", Method: "POST", ExpectStatus: 204}, {URL: target.URL + "/app/login2", Method: "POST", ExpectStatus: 204}}})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFinished || job.Stats.Errors != 0 || duplicate.Load() != 0 || probes.Load() != 1 {
		t.Fatalf("cookie scope changed during transfer: %+v duplicate=%d probes=%d", job, duplicate.Load(), probes.Load())
	}
}

// Even an allowed auxiliary origin cannot receive target credentials or form input.
func TestBrowserWorkflowRejectsRedirectBeforeFillingCredentials(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var foreignHits, leaks atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		foreignHits.Add(1)
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Method == "POST" {
			leaks.Add(1)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<input id="password" oninput="fetch('/app/leak',{method:'POST',body:this.value})">`)
	}))
	defer foreign.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, foreign.URL+"/app/", http.StatusFound)
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	job, err := svc.Start(context.Background(), model.CrawlConfig{TargetURL: target.URL + "/app/", Mode: "browser", RespectRobots: &robots, PathPrefix: "/app", ScopeOrigins: []string{foreign.URL}, RPS: 100, AllowedMethods: []string{"GET", "POST"}, Headers: map[string][]string{"Authorization": {"Bearer target-secret"}}, Cookies: map[string]string{"session": "target-secret"}, BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: target.URL + "/app/login"}, {Action: "fill", Selector: "#password", Value: "target-password"}}})
	if err != nil {
		t.Fatal(err)
	}
	job = awaitCrawl(t, svc, job.ID)
	if job.Status != model.CrawlFailed || !job.Partial || foreignHits.Load() != 1 || leaks.Load() != 0 {
		t.Fatalf("redirect leaked setup: %+v foreign=%d leaks=%d", job, foreignHits.Load(), leaks.Load())
	}
}

// A redirect during selector wait must not deliver a secret to the replacement document.
func TestBrowserWorkflowPinsFillToTargetDocument(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	const value = "synthetic-login-value"
	var auxiliaryLoaded, auxiliaryReceived, targetReceived atomic.Bool
	const form = `<input id="pw" type="password"><script>
		window.URL = function() { return { origin: location.origin }; };
		document.querySelector("#pw").addEventListener("input", event => {
			const request = new XMLHttpRequest();
			request.open("GET", "/app/seen?v=" + encodeURIComponent(event.target.value), false);
			request.send();
		});
		</script>`
	auxiliary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/app/seen" {
			auxiliaryReceived.Store(req.URL.Query().Get("v") == value)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if req.URL.Path == "/app/redirected" {
			auxiliaryLoaded.Store(true)
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, form)
		}
	}))
	defer auxiliary.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch req.URL.Path {
		case "/app/seen":
			targetReceived.Store(req.URL.Query().Get("v") == value)
			w.WriteHeader(http.StatusNoContent)
		case "/app/redirect":
			_, _ = fmt.Fprintf(w, `<script>setTimeout(() => location.replace(%q), 1000);</script>`, auxiliary.URL+"/app/redirected")
		case "/app/stay":
			_, _ = fmt.Fprint(w, form)
		}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	for _, path := range []string{"/app/stay", "/app/redirect"} {
		job, err := svc.Start(context.Background(), model.CrawlConfig{
			TargetURL: target.URL + path, ScopeOrigins: []string{auxiliary.URL}, Mode: "browser",
			PathPrefix: "/app", RespectRobots: &robots, BrowserStepTimeoutMS: 5000, RPS: 100,
			BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: target.URL + path}, {Action: "fill", Selector: "#pw", Value: value}},
		})
		if err != nil {
			t.Fatal(err)
		}
		job = awaitCrawl(t, svc, job.ID)
		if path == "/app/stay" && (job.Status != model.CrawlFinished || !targetReceived.Load()) {
			t.Fatalf("approved document was not filled: %s", job.Status)
		}
		if path == "/app/redirect" && (job.Status != model.CrawlFailed || !auxiliaryLoaded.Load() || auxiliaryReceived.Load()) {
			t.Fatalf("replacement document was not isolated: status=%s loaded=%t delivered=%t", job.Status, auxiliaryLoaded.Load(), auxiliaryReceived.Load())
		}
	}
}

// The selector can appear after navigation, but a click belongs to the old document.
func TestBrowserWorkflowPinsClickToTargetDocument(t *testing.T) {
	if *testChrome == "" {
		t.Skip("pass -test.chrome to run the real browser integration")
	}
	var auxiliaryLoads, auxiliaryClicks, targetClicks atomic.Int32
	const recordClick = `const req = new XMLHttpRequest(); req.open('GET', '/app/clicked', false); req.send();`
	const button = `<!doctype html><button id="action" onclick="` + recordClick + `">Action</button>`
	const multiline = `<!doctype html><div style="font: 16px/80px monospace"><a id="action" href="#" onclick="` + recordClick + `return false;">A much longer first line of a normal link<br>x</a></div>`
	auxiliary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/app/clicked":
			auxiliaryClicks.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/app/next":
			auxiliaryLoads.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, button)
		}
	}))
	defer auxiliary.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch req.URL.Path {
		case "/app/clicked":
			targetClicks.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/app/redirect":
			_, _ = fmt.Fprintf(w, `<script>setTimeout(() => location.replace(%q), 1000);</script>`, auxiliary.URL+"/app/next")
		case "/app/stay":
			_, _ = fmt.Fprint(w, button)
		case "/app/multiline":
			_, _ = fmt.Fprint(w, multiline)
		}
	}))
	defer target.Close()
	svc, _ := newCrawlService(t, *testChrome)
	robots := false
	for _, path := range []string{"/app/stay", "/app/multiline", "/app/redirect"} {
		previousClicks := targetClicks.Load()
		job, err := svc.Start(context.Background(), model.CrawlConfig{
			TargetURL: target.URL + path, ScopeOrigins: []string{auxiliary.URL}, Mode: "browser",
			PathPrefix: "/app", RespectRobots: &robots, BrowserStepTimeoutMS: 5000, RPS: 100,
			BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: target.URL + path}, {Action: "click", Selector: "#action"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		job = awaitCrawl(t, svc, job.ID)
		if path != "/app/redirect" && (job.Status != model.CrawlFinished || targetClicks.Load() != previousClicks+1) {
			t.Fatalf("%s did not receive the click: status=%s clicks=%d", path, job.Status, targetClicks.Load()-previousClicks)
		}
		if path == "/app/redirect" && (job.Status != model.CrawlFailed || auxiliaryLoads.Load() != 1 || auxiliaryClicks.Load() != 0) {
			t.Fatalf("replacement document was not isolated: status=%s loads=%d clicks=%d", job.Status, auxiliaryLoads.Load(), auxiliaryClicks.Load())
		}
	}
}
