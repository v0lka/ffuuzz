package replayer

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestReplayInitialRequestCannotEscapeTarget(t *testing.T) {
	var foreign, selected atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreign.Add(1) }))
	defer destination.Close()
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { selected.Add(1) }))
	defer target.Close()
	path := "@" + strings.TrimPrefix(destination.URL, "http://") + "/collect"
	for _, worker := range []bool{false, true} {
		ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: path,
			Headers: map[string][]string{"Authorization": {"Bearer private"}, "Cookie": {"session=private"}},
			BodyB64: base64.StdEncoding.EncodeToString([]byte("private body"))}}
		var wc *WorkerContext
		if worker {
			wc = NewWorkerContext(time.Second, zerolog.Nop())
			wc.Variables["path"] = path
			ex.Request.Path = "{{path}}"
		}
		result := New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, target.URL, wc)
		if !errors.Is(result.Err, ErrTargetScope) || result.RequestSent || result.FailurePhase != PhaseBeforeRequest {
			t.Fatalf("worker=%v result=%+v", worker, result)
		}
	}
	if foreign.Load() != 0 || selected.Load() != 0 {
		t.Fatal("rejected replay sent traffic", foreign.Load(), selected.Load())
	}
}

func TestReplayScopePreservesWirePathsAndBasePrefixes(t *testing.T) {
	for _, tc := range []struct{ basePath, path, query, want string }{
		{"", "/a%2Fb//../x", "q=1&q=2", "/a%2Fb//../x?q=1&q=2"},
		{"/prefix", "/items", "x=%2F", "/prefix/items?x=%2F"},
		{"", "//foreign.test/path", "", "//foreign.test/path"},
		{"", "/@foreign.test", "", "/@foreign.test"},
		{"", "/%2f%2fforeign.test", "", "/%2f%2fforeign.test"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.RequestURI != tc.want || r.Header.Get("Authorization") != "Bearer private" || string(body) != "payload" {
					t.Error("request changed", r.RequestURI, string(body))
				}
				w.WriteHeader(201)
			}))
			defer target.Close()
			ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: tc.path, Query: tc.query,
				Headers: map[string][]string{"Authorization": {"Bearer private"}},
				BodyB64: base64.StdEncoding.EncodeToString([]byte("payload"))}}
			result := New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, target.URL+tc.basePath, nil)
			if result.Err != nil || result.StatusCode != 201 {
				t.Fatal(result.Err, result.StatusCode)
			}
		})
	}
}
