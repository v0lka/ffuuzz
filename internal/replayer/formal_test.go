package replayer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestProbeKeepsFirstRedirectAndClientPolicy(t *testing.T) {
	var visits atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visits.Add(1) }))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, http.StatusFound) }))
	defer source.Close()
	client := source.Client()
	rep := New(client, zerolog.Nop())
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}, ReplayState: &model.ReplayState{StopRedirect: true}}
	r := rep.ReplayExchange(context.Background(), ex, source.URL, nil)
	if r.Err != nil || r.StatusCode != 302 || r.RespHeaders.Get("Location") != destination.URL || visits.Load() != 0 || client.CheckRedirect != nil {
		t.Fatalf("redirect probe=%+v visits=%d", r, visits.Load())
	}
	ex.ReplayState = nil
	r = rep.ReplayExchange(context.Background(), ex, source.URL, nil)
	if r.StatusCode != 302 || visits.Load() != 0 {
		t.Fatal("normal replay followed an out-of-origin redirect")
	}
}

func TestReplayResponseBodyIsBoundedAndMarkedPartial(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("a", (8<<20)+1))) }))
	defer server.Close()
	r := New(server.Client(), zerolog.Nop()).ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if !r.BodyTruncated || len(r.RespBody) != 8<<20 || !r.RequestSent {
		t.Fatal("response limit not represented")
	}
}
