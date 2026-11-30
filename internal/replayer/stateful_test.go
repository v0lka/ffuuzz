package replayer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

func statefulSession(t *testing.T) model.RecordingSession {
	t.Helper()
	session := model.RecordingSession{ID: "stateful", Entries: []model.Exchange{
		{RequestID: "create", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42,"access_token":"recorded-token"}`))}},
		{RequestID: "use", Request: model.RequestData{Method: "GET", Path: "/users/42", Headers: http.Header{"Authorization": {"Bearer recorded-token"}}}},
	}}
	var err error
	session.Entries, _, err = stateful.Prepare(context.Background(), session.Entries, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// Fresh-state preparation must use the same request admission policy as ordinary replay.
func TestStatefulReplayBudgetAndCancellation(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":73,"access_token":"fresh-token"}`)
	}))
	defer server.Close()
	rep := New(server.Client(), zerolog.Nop())
	var admitted, sent atomic.Int64
	exhausted := errors.New("test request limit")
	rep.Traffic = &TrafficPolicy{Wait: func(context.Context) error {
		if admitted.Add(1) > 1 {
			return exhausted
		}
		return nil
	}, Observe: func(e RequestEvent) {
		if e.Sent {
			sent.Add(1)
		}
	}}
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	results, err := rep.ReplaySession(context.Background(), statefulSession(t), server.URL, wc, nil)
	if err != nil || len(results) != 2 || results[1].Err == nil || results[1].RequestSent || calls.Load() != 1 || sent.Load() != 1 || admitted.Load() != 2 || wc.state != nil {
		t.Fatal("stateful replay escaped its transport budget")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results, err = rep.ReplaySession(ctx, statefulSession(t), server.URL, wc, nil)
	if !errors.Is(err, context.Canceled) || len(results) != 0 || calls.Load() != 1 || wc.state != nil {
		t.Fatal("cancelled replay sent traffic or retained producer state")
	}
}

// Every replay gets new IDs and tokens; saving/reloading does not freeze old values.
func TestStatefulReplayFreshAndConcurrent(t *testing.T) {
	var next, consumed atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/users" {
			id := next.Add(1) + 100
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			_, _ = fmt.Fprintf(w, `{"id":%d,"access_token":"token-%d"}`, id, id)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/users/")
		if r.Header.Get("Authorization") != "Bearer token-"+id || id == "42" {
			http.Error(w, "stale or mixed state", http.StatusUnauthorized)
			return
		}
		consumed.Add(1)
		w.WriteHeader(204)
	}))
	defer server.Close()
	session := statefulSession(t)
	encoded, _ := json.Marshal(session)
	var restored model.RecordingSession
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	rep := New(server.Client(), zerolog.Nop())
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			results, err := rep.ReplaySession(context.Background(), restored, server.URL, nil, nil)
			if err != nil || len(results) != 2 || results[1].Err != nil || results[1].StatusCode != 204 {
				t.Errorf("fresh replay failed: count=%d err=%v", len(results), err)
			}
		})
	}
	wg.Wait()
	after, _ := json.Marshal(restored)
	if consumed.Load() != 12 || string(after) != string(encoded) {
		t.Fatal("replays lost state or changed the saved artifact")
	}
}

// Missing or failed setup never silently sends a stale dependent request.
func TestStatefulReplayMissingProducer(t *testing.T) {
	for _, status := range []int{200, 401, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls, rejected atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{"unrelated":73}`)
			}))
			defer server.Close()
			rep := New(server.Client(), zerolog.Nop())
			rep.Traffic = &TrafficPolicy{Observe: func(e RequestEvent) {
				if e.Rejected {
					rejected.Add(1)
				}
			}}
			results, err := rep.ReplaySession(context.Background(), statefulSession(t), server.URL, nil, nil)
			if err != nil || len(results) != 2 || results[1].Err == nil || results[1].RequestSent || results[1].FailurePhase != PhaseBeforeRequest || calls.Load() != 1 || rejected.Load() != 1 {
				t.Fatal("missing producer sent a stale request or bypassed accounting")
			}
		})
	}
}

// Producer text that resembles a manual template is inserted only once.
func TestStatefulReplayDoesNotExpandResponseTemplates(t *testing.T) {
	var token string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":73,"access_token":"{{private}}"}`)
			return
		}
		token = r.Header.Get("Authorization")
		w.WriteHeader(204)
	}))
	defer server.Close()
	wc := NewWorkerContext(time.Second, zerolog.Nop())
	wc.Variables["private"] = "should-stay-private"
	results, err := New(nil, zerolog.Nop()).ReplaySession(context.Background(), statefulSession(t), server.URL, wc, nil)
	if err != nil || len(results) != 2 || results[1].Err != nil || token != "Bearer {{private}}" || wc.state != nil {
		t.Fatal("response text was recursively expanded or state outlived its replay")
	}
}

// A bound consumer needs its enclosing session, even through the single-step API.
func TestStatefulReplayExchangeRequiresSession(t *testing.T) {
	ex := statefulSession(t).Entries[1]
	before := model.CloneExchange(ex)
	rep := New(nil, zerolog.Nop())
	for _, wc := range []*WorkerContext{nil, NewWorkerContext(time.Second, zerolog.Nop())} {
		result := rep.ReplayExchange(context.Background(), ex, "http://127.0.0.1:1", wc)
		if result.Err == nil || result.RequestSent || result.FailurePhase != PhaseBeforeRequest {
			t.Fatal("standalone exchange ignored its bindings")
		}
	}
	if !reflect.DeepEqual(ex, before) {
		t.Fatal("preparation modified the saved request")
	}
}
