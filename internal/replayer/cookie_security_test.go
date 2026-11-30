package replayer

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type cookieScopeTransport func(*http.Request) (*http.Response, error)

func (f cookieScopeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReplayRedirectCookiesStayWithinResponseScope(t *testing.T) {
	for _, mode := range []string{"shared_jar", "manual_jar", "separate_client_jar", "suppressed", "same_host_path"} {
		t.Run(mode, func(t *testing.T) {
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			if mode == "manual_jar" {
				wc.Client.Jar = nil
			}
			if mode == "separate_client_jar" {
				jar, err := cookiejar.New(nil)
				if err != nil {
					t.Fatal(err)
				}
				wc.Client.Jar = jar
			}
			// Ordinary replay now rejects other origins entirely. Exercise cookie
			// scoping among paths of the permitted origin for every jar mode.
			destination := "http://origin.test/account/login"
			wc.Client.Transport = cookieScopeTransport(func(req *http.Request) (*http.Response, error) {
				header := make(http.Header)
				status := http.StatusOK
				if req.URL.Path == "/start" {
					status = http.StatusFound
					header.Set("Location", destination)
				} else {
					header.Set("Set-Cookie", "foreign=other-session")
				}
				return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
			})
			ex := model.Exchange{Request: model.RequestData{Method: http.MethodGet, Path: "/start"}}
			if mode == "suppressed" {
				ex.ReplayState = &model.ReplayState{SuppressCookies: true}
			}
			result := New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, "http://origin.test", wc)
			if result.Err != nil || result.StatusCode != http.StatusOK {
				t.Fatalf("replay failed: status=%d error=%v", result.StatusCode, result.Err)
			}
			origin, err := url.Parse("http://origin.test/public")
			if err != nil {
				t.Fatal(err)
			}
			if cookies := wc.CookieJar.Cookies(origin); len(cookies) != 0 {
				t.Fatalf("foreign response cookie leaked to initial host or unrelated path: %v", cookies)
			}
			final, err := url.Parse(strings.TrimSuffix(destination, "/login") + "/resource")
			if err != nil {
				t.Fatal(err)
			}
			cookies := wc.CookieJar.Cookies(final)
			want := 1
			if mode == "suppressed" {
				want = 0
			}
			if len(cookies) != want {
				t.Fatalf("final host cookie count=%d, want=%d: %v", len(cookies), want, cookies)
			}
		})
	}
}
