package replayer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

func TestHTTPGuardChecksSubstitutionsAndJarCookiesWithoutTrafficPolicy(t *testing.T) {
	var wire, checked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { wire.Add(1); w.WriteHeader(204) }))
	defer server.Close()
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["path"] = "blocked"
	u, _ := url.Parse(server.URL)
	wc.CookieJar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "secret", Path: "/"}})
	denied := errors.New("denied")
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{
		Check: func(_ context.Context, req *http.Request) error {
			checked.Add(1)
			if req.URL.Path != "/blocked" || req.Header.Get("Cookie") != "session=secret" {
				t.Error("guard did not see final request")
			}
			return denied
		},
	})
	r := New(nil, zerolog.Nop()).ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/{{path}}"}}, server.URL, wc)
	if !errors.Is(r.Err, denied) || r.RequestSent || wire.Load() != 0 || checked.Load() != 1 {
		t.Fatal("guard bypassed", r.Err, wire.Load(), checked.Load())
	}
}

func TestHTTPGuardRedirectsRequirePermissionAndCheckFinalDestination(t *testing.T) {
	var wire atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wire.Add(1)
		http.Redirect(w, r, "/excluded", http.StatusFound)
	}))
	defer server.Close()
	for _, allowed := range []bool{false, true} {
		var attempts atomic.Int64
		guard := &traffic.HTTPGuard{Check: func(_ context.Context, req *http.Request) error {
			if req.URL.Path == "/excluded" {
				return errors.New("excluded path")
			}
			return nil
		}, Admit: func(context.Context, *http.Request) (func(), error) { attempts.Add(1); return nil, nil }}
		if allowed {
			guard.CheckRedirect = func(*http.Request, []*http.Request) error { return nil }
		}
		ctx := traffic.WithHTTPGuard(context.Background(), guard)
		r := New(nil, zerolog.Nop()).ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/start"}}, server.URL, nil)
		if r.ReleaseResponse != nil {
			r.ReleaseResponse()
		}
		if attempts.Load() != 1 || !allowed && (r.Err != nil || r.StatusCode != 302) || allowed && r.Err == nil {
			t.Fatal("redirect policy bypassed", allowed, attempts.Load(), r.Err)
		}
	}
	if wire.Load() != 2 {
		t.Fatal("excluded redirect reached wire", wire.Load())
	}
}

func TestHTTPGuardDeniesHiddenRetryBeforeAnotherWrite(t *testing.T) {
	var wire, attempts, settled atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wire.Add(1) == 2 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{Admit: func(context.Context, *http.Request) (func(), error) {
		if attempts.Add(1) == 3 {
			return nil, errors.New("attempt limit")
		}
		return func() { settled.Add(1) }, nil
	}})
	rep := New(server.Client(), zerolog.Nop())
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
	first := rep.ReplayExchange(ctx, ex, server.URL, nil)
	if first.Err != nil {
		t.Fatal(first.Err)
	}
	if first.ReleaseResponse != nil {
		first.ReleaseResponse()
	}
	second := rep.ReplayExchange(ctx, ex, server.URL, nil)
	if second.Err == nil || wire.Load() != 2 || attempts.Load() != 3 || settled.Load() != 2 {
		t.Fatal("hidden retry escaped guard", second.Err, wire.Load(), attempts.Load(), settled.Load())
	}
}

func TestHTTPGuardTaskCancellationInterruptsBodyAndSettlesLease(t *testing.T) {
	headers := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		close(headers)
		<-r.Context().Done()
	}))
	defer server.Close()
	task, cancel := context.WithCancel(context.Background())
	defer cancel()
	var settled atomic.Int64
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{Context: task, Lane: traffic.New(1, 100), Admit: func(context.Context, *http.Request) (func(), error) {
		return func() { settled.Add(1) }, nil
	}})
	result := make(chan ExchangeResult, 1)
	go func() {
		result <- New(server.Client(), zerolog.Nop()).ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	}()
	select {
	case <-headers:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not start")
	}
	if settled.Load() != 0 {
		t.Fatal("lease released before response body completed")
	}
	cancel()
	select {
	case r := <-result:
		if !errors.Is(r.Err, context.Canceled) || !r.RequestSent || settled.Load() != 1 {
			t.Fatal("task cancellation lost body/lease", r.Err, settled.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task cancellation did not interrupt body")
	}
}

func TestHTTPGuardLimitChangeAfterReservationBlocksWireAndSettles(t *testing.T) {
	var wire, settled atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { wire.Add(1) }))
	defer server.Close()
	lane := traffic.New(2, 100)
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{Lane: lane, Admit: func(context.Context, *http.Request) (func(), error) {
		lane.SetLimitsVersion(2, 1, 50)
		return func() { settled.Add(1) }, nil
	}})
	r := New(server.Client(), zerolog.Nop()).ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if !errors.Is(r.Err, traffic.ErrHTTPAdmissionChanged) || r.RequestSent || wire.Load() != 0 || settled.Load() != 1 {
		t.Fatal("obsolete reserved lease reached wire", r.Err, wire.Load(), settled.Load())
	}
}

func TestHTTPGuardRequeuesObsoleteSlotBeforeReservation(t *testing.T) {
	var wire, acquired, reserved atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { wire.Add(1); w.WriteHeader(204) }))
	defer server.Close()
	lane, global := traffic.New(2, 1000), traffic.New(2, 1000)
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{Lane: lane, Admit: func(context.Context, *http.Request) (func(), error) { reserved.Add(1); return nil, nil }})
	rep := New(server.Client(), zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Acquire: func(ctx context.Context) (func(), error) {
		release, err := global.Acquire(ctx)
		if acquired.Add(1) == 1 {
			lane.SetLimitsVersion(2, 1, 500)
		}
		return release, err
	}}
	r := rep.ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if r.Err != nil || acquired.Load() != 2 || reserved.Load() != 1 || wire.Load() != 1 {
		t.Fatal("obsolete slot was charged or dispatched", r.Err, acquired.Load(), reserved.Load(), wire.Load())
	}
}

func TestHTTPGuardDisablesInjectedProxyWithoutChangingManualClient(t *testing.T) {
	var direct, proxied atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1); w.WriteHeader(204) }))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1); w.WriteHeader(204) }))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	transport := &http.Transport{Proxy: http.ProxyURL(u)}
	defer transport.CloseIdleConnections()
	rep := New(&http.Client{Transport: transport}, zerolog.Nop())
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
	guarded := rep.ReplayExchange(traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{}), ex, target.URL, nil)
	manual := rep.ReplayExchange(context.Background(), ex, target.URL, nil)
	if guarded.Err != nil || manual.Err != nil || direct.Load() != 1 || proxied.Load() != 1 {
		t.Fatal("proxy policy changed or escaped", guarded.Err, manual.Err, direct.Load(), proxied.Load())
	}
}

func TestHTTPGuardDisablesConditionalProxyOnRedirect(t *testing.T) {
	var direct, proxied, proxyChecks atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/next", http.StatusFound)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1); w.WriteHeader(204) }))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	transport := &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
		proxyChecks.Add(1)
		if req.URL.Path == "/next" {
			return u, nil
		}
		return nil, nil
	}}
	defer transport.CloseIdleConnections()
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }})
	r := New(&http.Client{Transport: transport}, zerolog.Nop()).ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/start"}}, target.URL, nil)
	if r.Err != nil || direct.Load() != 2 || proxied.Load() != 0 || proxyChecks.Load() != 0 {
		t.Fatal("conditional redirect proxy escaped", r.Err, direct.Load(), proxied.Load(), proxyChecks.Load())
	}
}
