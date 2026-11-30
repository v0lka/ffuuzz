package replayer

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestReplayDoesNotSendSecretsToAnotherOrigin(t *testing.T) {
	var foreign atomic.Int64
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreign.Add(1) }))
	defer dest.Close()
	for _, worker := range []bool{false, true} {
		for _, code := range []int{302, 307, 308} {
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL+"/collect", code) }))
			client := source.Client()
			rep := New(client, zerolog.Nop())
			var wc *WorkerContext
			if worker {
				wc = NewWorkerContext(time.Second, zerolog.Nop())
				u, _ := url.Parse(source.URL)
				wc.CookieJar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "private-cookie"}})
			}
			ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/", BodyB64: base64.StdEncoding.EncodeToString([]byte("private-body")), Headers: map[string][]string{"X-Api-Key": {"private-key"}, "Authorization": {"Bearer private-auth"}, "Cookie": {"manual=private"}}}}
			result := rep.ReplayExchange(context.Background(), ex, source.URL, wc)
			source.Close()
			if result.Err != nil || result.StatusCode != code || result.RespHeaders.Get("Location") != dest.URL+"/collect" || foreign.Load() != 0 {
				t.Fatalf("worker=%v code=%d status=%d err=%v foreign=%d", worker, code, result.StatusCode, result.Err, foreign.Load())
			}
			if client.CheckRedirect != nil {
				t.Fatal("shared client was mutated")
			}
		}
	}
}

func TestReplayPreservesSameOriginRedirectAndStopPolicy(t *testing.T) {
	var final atomic.Int64
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || string(body) != "payload" || r.Header.Get("X-Api-Key") != "private" {
			t.Error("same-origin replay lost request data")
		}
		final.Add(1)
		w.WriteHeader(201)
	}))
	defer source.Close()
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/start", BodyB64: base64.StdEncoding.EncodeToString([]byte("payload")), Headers: map[string][]string{"X-Api-Key": {"private"}}}}
	rep := New(source.Client(), zerolog.Nop())
	result := rep.ReplayExchange(context.Background(), ex, source.URL, nil)
	if result.Err != nil || result.StatusCode != 201 || final.Load() != 1 {
		t.Fatal("same-origin redirect failed", result.Err, result.StatusCode)
	}
	ex.ReplayState = &model.ReplayState{StopRedirect: true}
	result = rep.ReplayExchange(context.Background(), ex, source.URL, nil)
	if result.Err != nil || result.StatusCode != 307 || final.Load() != 1 {
		t.Fatal("probe stop policy was overridden")
	}
}

func TestReplayRedirectScopeRejectsSchemePortAndCallbackRewrites(t *testing.T) {
	base, _ := url.Parse("https://target.test")
	for _, tc := range []struct {
		raw     string
		allowed bool
	}{
		{"https://TARGET.test:443/next", true}, {"http://target.test/", false}, {"https://target.test:8443/", false}, {"https://other.test/", false}, {"https://user:pass@target.test/", false},
	} {
		u, _ := url.Parse(tc.raw)
		if sameReplayOrigin(base, u) != tc.allowed {
			t.Error("scope", tc.raw)
		}
	}
	client := &http.Client{CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		r.URL, _ = url.Parse("https://foreign.test")
		return nil
	}}
	scoped := scopedReplayClient(client, base)
	req, _ := http.NewRequest("GET", "https://target.test/next", nil)
	if err := scoped.CheckRedirect(req, []*http.Request{{URL: base}}); err != http.ErrUseLastResponse {
		t.Fatal("callback widened redirect scope")
	}
	if client.CheckRedirect == nil {
		t.Fatal("original policy lost")
	}
}
