package endpoint

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestResolverRecordPathAdmissionIsBoundedAndCancelable(t *testing.T) {
	for _, barrier := range []bool{false, true} {
		t.Run(map[bool]string{false: "queue", true: "writer_barrier"}[barrier], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := NewResolver(newMockMerger(), testLogger())
				defer func() { _ = r.Close(context.Background()) }()
				o := Origin{Scheme: "http", Host: "bounded.test", Port: 80}
				q := r.queue(o)
				if barrier {
					if err := q.writers.Acquire(context.Background(), captureWriters); err != nil {
						t.Fatal(err)
					}
					defer q.writers.Release(captureWriters)
				} else {
					for range cap(q.slots) {
						q.slots <- struct{}{}
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				called := false
				err := r.RecordPath(ctx, o, "/api/alpha", func(string) error { called = true; return nil })
				if !errors.Is(err, context.DeadlineExceeded) || called {
					t.Fatal("expired admission reached persistence", err, called)
				}
				if barrier && len(q.slots) != 0 {
					t.Fatal("canceled writer leaked queue capacity", len(q.slots))
				}
			})
		})
	}
}

func TestResolverAcknowledgedWriteReconcilesAtCaptureDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockMerger()
		r := NewResolver(m, testLogger())
		defer func() { _ = r.Close(context.Background()) }()
		o := Origin{Scheme: "http", Host: "deadline.test", Port: 80}
		for _, path := range []string{"/api/alpha", "/api/beta"} {
			if err := r.RecordPath(context.Background(), o, path, func(string) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		err := r.RecordPath(ctx, o, "/api/gamma", func(string) error { cancel(); return nil })
		if err != nil {
			t.Fatal("acknowledged write became a failed capture", err)
		}
		synctest.Wait()
		if len(m.getMergeCalls()) != 1 {
			t.Fatal("capture deadline dropped acknowledged merge work", m.getMergeCalls())
		}
	})
}

func TestTrieCapturePathUsesOnlyStatisticalRules(t *testing.T) {
	root := newTrieNode()
	root.observe(SplitPathSegments("/users/{_}/detail"))
	if got := root.capturePath(SplitPathSegments("/users/me/detail"), "/users/me/detail"); got != "/users/me/detail" {
		t.Fatal("heuristic placeholder absorbed a literal", got)
	}
	root.observe(SplitPathSegments("/users/alpha/detail"))
	root.observe(SplitPathSegments("/users/beta/detail"))
	root.collapse([]string{"users"})
	if got := root.capturePath(SplitPathSegments("/users/new/unknown"), "/users/new/unknown"); got != "/users/{_}/unknown" {
		t.Fatal("known collapse lost an unseen suffix", got)
	}
}
