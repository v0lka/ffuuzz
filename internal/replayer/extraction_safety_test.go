package replayer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Large responses must retain only the requested captures, even with many rules.
func TestExtractionOwnsSmallValuesWithoutRetainingBodyCopies(t *testing.T) {
	for _, count := range []int{1, 16, 64} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			body := bytes.Repeat([]byte("x"), 1<<20)
			copy(body, "token=ok\n")
			rules := make([]ExtractionRule, count)
			for i := range rules {
				rules[i] = ExtractionRule{Name: fmt.Sprintf("token%d", i), Source: "body", Regex: `token=(ok)`}
			}
			prepared, err := prepareExtractionRules(rules)
			if err != nil {
				t.Fatal(err)
			}
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			if err := wc.extractVariables(nil, body, prepared, true); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			useful := 0
			for _, v := range wc.Variables {
				if v != "ok" {
					t.Fatal(v)
				}
				useful += len(v)
			}
			retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			allocated := after.TotalAlloc - before.TotalAlloc
			t.Logf("rules=%d useful_bytes=%d retained_bytes=%d allocated_bytes=%d", count, useful, retained, allocated)
			if useful != 2*count || retained > 2<<20 || allocated > 2<<20 {
				t.Fatal("extraction copied full response buffers")
			}
			runtime.KeepAlive(wc)
			runtime.KeepAlive(body)
			runtime.KeepAlive(prepared)
		})
	}
}

// Shared compiled regexes remain safe while every observation owns its values.
func TestConcurrentExtractionContextsAreIndependent(t *testing.T) {
	prepared, err := prepareExtractionRules([]ExtractionRule{{Name: "token", Source: "body", Regex: `token=(\w+)`}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			value := fmt.Sprintf("value%d", i)
			if err := wc.extractVariables(nil, []byte("token="+value), prepared, true); err != nil || wc.Variables["token"] != value {
				t.Errorf("context %d: %v %v", i, wc.Variables, err)
			}
		})
	}
	wg.Wait()
}

// Optional captures and binary/Unicode values retain the original regexp semantics.
func TestExtractionCaptureOwnershipAndEmptyGroups(t *testing.T) {
	for _, source := range []string{"body", "header"} {
		t.Run(source, func(t *testing.T) {
			wc := NewWorkerContext(time.Second, zerolog.Nop())
			data := []byte("token=ёж")
			response := &http.Response{Header: http.Header{"X-Token": {string(data)}}}
			rule := ExtractionRule{Name: "token", Source: source, Header: "X-Token", Regex: `token=(.+)`}
			if err := wc.ExtractVariables(response, data, []ExtractionRule{rule}); err != nil {
				t.Fatal(err)
			}
			copy(data, "changed")
			response.Header.Set("X-Token", "changed")
			if wc.Variables["token"] != "ёж" {
				t.Fatal("value aliases its input", wc.Variables)
			}
			rule.Regex = `(a)?z`
			response.Header.Set("X-Token", "z")
			if err := wc.ExtractVariables(response, []byte("z"), []ExtractionRule{rule}); err != nil {
				t.Fatal(err)
			}
			if value, ok := wc.Variables["token"]; !ok || value != "" {
				t.Fatal("optional capture changed", wc.Variables)
			}
		})
	}
}

// Resource exhaustion is explicit; a replacement frees its previous logical size.
func TestExtractionUsesExistingSessionMemoryLimit(t *testing.T) {
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["large"] = strings.Repeat("x", MaxSessionResponseMemory-2)
	rule := ExtractionRule{Name: "small", Source: "body", Regex: `(ok)`}
	if err := wc.ExtractVariables(nil, []byte("ok"), []ExtractionRule{rule}); err != nil {
		t.Fatal("exact limit rejected", err)
	}
	rule.Name = "overflow"
	if err := wc.ExtractVariables(nil, []byte("ok"), []ExtractionRule{rule}); !errors.Is(err, ErrResponseMemory) {
		t.Fatal("unbounded values", err)
	}
	if _, exists := wc.Variables["overflow"]; exists {
		t.Fatal("rejected value was stored")
	}
	rule.Name = "large"
	if err := wc.ExtractVariables(nil, []byte("ok"), []ExtractionRule{rule}); err != nil || wc.Variables["large"] != "ok" {
		t.Fatal("replacement did not reclaim size", err)
	}
}

// Only a missing value from incomplete data blocks a dependent request; headers stay usable.
func TestSessionExtractionRespectsBodyCompleteness(t *testing.T) {
	const limit = 8 << 20
	for _, kind := range []string{"complete", "path", "query", "header", "body", "independent", "previous", "refresh"} {
		t.Run(kind, func(t *testing.T) {
			full := strings.Repeat("x", limit-len("token=abc")) + "token=abcdef"
			if kind == "complete" {
				full = strings.Repeat("x", limit-len("token=abcdef")) + "token=abcdef"
			}
			var calls atomic.Int32
			seen := make(chan string, 4)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == "/first" {
					w.Header().Set("X-Session", "header-ok")
					_, _ = io.WriteString(w, full)
					return
				}
				if r.URL.Path == "/fresh" {
					_, _ = io.WriteString(w, "token=fresh")
					return
				}
				seen <- r.Header.Get("X-Token") + "/" + r.Header.Get("X-Session")
				_, _ = io.WriteString(w, "done")
			}))
			defer target.Close()
			rep := New(nil, zerolog.Nop())
			wc := NewWorkerContext(5*time.Second, zerolog.Nop())
			next := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/next", Headers: map[string][]string{"X-Token": {"{{token}}"}, "X-Session": {"{{session}}"}}}}
			switch kind {
			case "path":
				next.Request.Path = "/next/{{token}}"
				delete(next.Request.Headers, "X-Token")
			case "query":
				next.Request.Query = "token={{token}}"
				delete(next.Request.Headers, "X-Token")
			case "body":
				delete(next.Request.Headers, "X-Token")
				next.Request.Method = "POST"
				next.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte("{{token}}"))
			case "independent":
				delete(next.Request.Headers, "X-Token")
			case "previous":
				wc.Variables["token"] = "previous"
			}
			entries := []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/first"}}}
			if kind == "refresh" {
				entries = append(entries, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/fresh"}})
			}
			entries = append(entries, next)
			results, err := rep.ReplaySession(context.Background(), model.RecordingSession{Entries: entries}, target.URL, wc, []ExtractionRule{{Name: "token", Source: "body", Regex: `token=([a-z]+)$`}, {Name: "session", Source: "header", Header: "X-Session", Regex: `(header-ok)`}})
			defer model.ReleaseExchangeResults(results)
			if err != nil || len(results) != len(entries) {
				t.Fatal("session failed", err, len(results))
			}
			if results[0].BodyTruncated != (kind != "complete") {
				t.Fatal("wrong boundary semantics")
			}
			last := results[len(results)-1]
			blocked := kind == "path" || kind == "query" || kind == "header" || kind == "body"
			if blocked {
				if calls.Load() != 1 || last.RequestSent || last.Err == nil || !strings.Contains(last.Err.Error(), "unavailable after an incomplete response") {
					t.Fatal("untrusted token reached target", calls.Load(), last.Err)
				}
				if _, ok := wc.Variables["token"]; ok {
					t.Fatal("truncated token was saved")
				}
			} else {
				if last.Err != nil || calls.Load() != int32(len(entries)) {
					t.Fatal("independent or valid step was blocked", last.Err, calls.Load())
				}
				want := map[string]string{"complete": "abcdef/header-ok", "independent": "/header-ok", "previous": "previous/header-ok", "refresh": "fresh/header-ok"}[kind]
				if got := <-seen; got != want {
					t.Fatalf("got %q want %q", got, want)
				}
			}
		})
	}
}

// The existing literal-placeholder and token-through-intermediate-response behavior stays intact.
func TestExtractionPreservesUnmatchedAndLiteralVariables(t *testing.T) {
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["token"] = "valid"
	if err := wc.ExtractVariables(nil, []byte("unrelated"), []ExtractionRule{{Name: "token", Source: "body", Regex: `token=(\w+)`}}); err != nil {
		t.Fatal(err)
	}
	got, err := wc.substituteBounded("{{token}}/{{literal}}", 1024)
	if err != nil || got != "valid/{{literal}}" {
		t.Fatal(got, err)
	}
}

// The session propagates extraction exhaustion without sending its dependent step.
func TestSessionStopsBeforeTrafficWhenVariableMemoryIsExhausted(t *testing.T) {
	var calls int
	rep := New(&http.Client{Transport: extractionTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("token=ok")), Request: req}, nil
	})}, zerolog.Nop())
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	wc.Client = rep.DefaultClient
	wc.Variables["existing"] = strings.Repeat("x", MaxSessionResponseMemory)
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/first"}}, {Request: model.RequestData{Method: "GET", Path: "/next", Headers: map[string][]string{"X-Token": {"{{token}}"}}}}}}
	results, err := rep.ReplaySession(context.Background(), session, "http://example.test", wc, []ExtractionRule{{Name: "token", Source: "body", Regex: `token=(ok)`}})
	defer model.ReleaseExchangeResults(results)
	if !errors.Is(err, ErrResponseMemory) || calls != 1 || len(results) != 1 {
		t.Fatal("extraction exhaustion was ignored", err, calls, len(results))
	}
	if _, exists := wc.Variables["token"]; exists {
		t.Fatal("over-budget value was retained")
	}
}
