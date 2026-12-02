package endpoint

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Queue admission must return the path already collapsed by the active worker.
func TestResolverObservePathAfterConcurrentCollapse(t *testing.T) {
	for _, tc := range []struct{ prefix, suffix string }{{"/v1/", ""}, {"/v1/group/", "/detail"}} {
		t.Run(tc.prefix+tc.suffix, func(t *testing.T) {
			m := &gatedMerger{mockMerger: newMockMerger(), release: make(chan struct{}), started: make(chan struct{}, 2)}
			r := NewResolver(m, testLogger())
			t.Cleanup(func() { _ = r.Close(context.Background()) })
			origin := Origin{Scheme: "https", Host: "concurrent.invalid", Port: 443}
			path := func(segment string) string { return tc.prefix + segment + tc.suffix }
			for _, segment := range []string{"alpha", "beta", "gamma"} {
				r.ObservePath(origin, path(segment))
			}
			select {
			case <-m.started:
			case <-time.After(3 * time.Second):
				t.Fatal("initial merge did not start")
			}
			if got := r.ObservePath(origin, path("delta")); got != path("delta") {
				t.Fatal("single literal collapsed before the threshold", got)
			}
			// Occupy every remaining permit so the next observer must release its lock.
			q := r.queue(origin)
			reserved := cap(q.slots) - len(q.slots)
			for range reserved {
				q.slots <- struct{}{}
			}
			result := make(chan string, 1)
			go func() { result <- r.ObservePath(origin, path("epsilon")) }()
			// Wait for insertion, not elapsed time, before releasing the active worker.
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			poll := time.NewTicker(time.Millisecond)
			defer poll.Stop()
			for {
				r.mu.Lock()
				node := r.tries[origin]
				for _, segment := range SplitPathSegments(path("epsilon")) {
					if node != nil {
						node = node.children[segment]
					}
				}
				inserted := node != nil
				r.mu.Unlock()
				if inserted {
					break
				}
				select {
				case <-deadline.C:
					t.Fatal("observer did not reach queue admission")
				case <-poll.C:
				}
			}
			// The worker drains the new collapse before freeing its admission permit.
			close(m.release)
			select {
			case got := <-result:
				if got != path(Placeholder) {
					t.Fatalf("returned stale path %q, want %q", got, path(Placeholder))
				}
			case <-time.After(3 * time.Second):
				t.Fatal("observer did not resume")
			}
			calls := m.getMergeCalls()
			if len(calls) != 2 || !slices.Contains(calls[1].SourcePrefixes, tc.prefix+"epsilon") {
				t.Fatalf("collapse was lost or scheduled twice: %+v", calls)
			}
			if len(q.slots) != reserved {
				t.Fatal("queue permit leaked", len(q.slots), reserved)
			}
		})
	}
}

// A pending collapse in another branch cannot rewrite the current request.
func TestResolverObservePathUnrelatedCollapse(t *testing.T) {
	r := NewResolver(newMockMerger(), testLogger())
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	origin := Origin{Scheme: "https", Host: "branches.invalid", Port: 443}
	root := newTrieNode()
	for _, path := range []string{"/api/alpha", "/api/beta", "/api/gamma"} {
		root.observe(SplitPathSegments(path))
	}
	r.mu.Lock()
	r.tries[origin] = root
	r.mu.Unlock()
	if got := r.ObservePath(origin, "/health/ping"); got != "/health/ping" {
		t.Fatalf("unrelated collapse rewrote the request: %q", got)
	}
}

// Preserve surviving literals and suffixes when several ancestors were absorbed.
func TestTrieObservedPath(t *testing.T) {
	root := newTrieNode()
	for _, path := range []string{"/users/alpha/orders/one", "/users/beta/orders/two"} {
		root.observe(SplitPathSegments(path))
	}
	root.collapse([]string{"users"})
	root.collapse([]string{"users", Placeholder, "orders"})
	root.observe(SplitPathSegments("/users/literal/orders/fixed"))
	for _, tc := range []struct{ input, want string }{
		{"/users/alpha/orders/one", "/users/{_}/orders/{_}"},
		{"/users/beta/orders/two", "/users/{_}/orders/{_}"},
		{"/users/literal/orders/fixed", "/users/literal/orders/fixed"},
		{"/users/{_}/orders/{_}", "/users/{_}/orders/{_}"},
		{"/health/ping", "/health/ping"},
		{"/", "/"}, {"", ""},
	} {
		if got := root.observedPath(SplitPathSegments(tc.input), tc.input); got != tc.want {
			t.Fatalf("path %q resolved to %q, want %q", tc.input, got, tc.want)
		}
	}
}
