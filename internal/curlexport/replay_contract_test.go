package curlexport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/replayer"
)

// Compare bytes received by a real server, including significant prefix slashes.
func TestExportAndReplayShareExactRequestTarget(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl executable unavailable")
	}
	for _, tc := range []struct {
		prefix, path, query, want string
		forceQuery                bool
	}{
		{"/", "/item", "x=1&x=2", "//item?x=1&x=2", false},
		{"/api/", "/item", "q=%2F", "/api//item?q=%2F", false},
		{"/api//", "/../%2e%2e//a%2Fb", "", "/api///../%2e%2e//a%2Fb", false},
		{"", "//foreign.test/x", "", "//foreign.test/x", false},
		{"", "/action", "", "/action?", true},
		{"/api/", "/action", "", "/api//action?", true},
		{"", "/action", "a=1", "/action?a=1", true},
		{"", "/a b", "", "/a%20b", false},
		{"", "/a b", "", "/a%20b?", true},
		{"/api root/", "/a b//café", "x=%2f&x=two+words&empty=&bare", "/api%20root//a%20b//caf%C3%A9?x=%2f&x=two+words&empty=&bare", false},
		{"/api/", "/a%20b/%2f//caf%C3%A9", "x=%2f&x=two+words&empty=&bare", "/api//a%20b/%2f//caf%C3%A9?x=%2f&x=two+words&empty=&bare", false},
		{"", "/café/雪", "q=%E9%9B%AA", "/caf%C3%A9/%E9%9B%AA?q=%E9%9B%AA", false},
	} {
		t.Run(tc.want, func(t *testing.T) {
			received := make(chan string, 2)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- r.RequestURI
				w.WriteHeader(http.StatusNoContent)
			}))
			defer target.Close()
			base := target.URL + tc.prefix
			ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: tc.path, Query: tc.query, ForceQuery: tc.forceQuery}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result := replayer.New(nil, zerolog.Nop()).ReplayExchange(ctx, ex, base, nil)
			if result.Err != nil || result.StatusCode != http.StatusNoContent {
				t.Fatal("replay failed", result.Err)
			}
			rendered, err := Render(base, ex)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := exec.CommandContext(ctx, "sh", "-c", rendered.Command).CombinedOutput(); err != nil {
				t.Fatalf("export failed: %v: %s", err, data)
			}
			for range 2 {
				select {
				case uri := <-received:
					if uri != tc.want {
						t.Errorf("request target changed: %q, want %q", uri, tc.want)
					}
				case <-ctx.Done():
					t.Fatal("target did not receive both requests")
				}
			}
			tx := recorder.ExchangeToTxRecord(ex, base)
			recorded, err := url.Parse(tx.URL)
			if err != nil || recorded.String() != target.URL+tc.want {
				t.Fatal("recorded URL differs from replay", tx.URL, err)
			}
		})
	}
}
