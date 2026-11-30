package endpoint

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type gatedMerger struct {
	*mockMerger
	release   chan struct{}
	started   chan struct{}
	active    atomic.Int32
	peak      atomic.Int32
	completed atomic.Int32
}

func (m *gatedMerger) MergeRecordings(ctx context.Context, origin Origin, sources []string, target string) (int, error) {
	active := m.active.Add(1)
	defer m.active.Add(-1)
	for peak := m.peak.Load(); active > peak; peak = m.peak.Load() {
		if m.peak.CompareAndSwap(peak, active) {
			break
		}
	}
	select {
	case m.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-m.release:
		n, err := m.mockMerger.MergeRecordings(ctx, origin, sources, target)
		m.completed.Add(1)
		return n, err
	}
}

// Successive collapses of one origin must reach the database in trie-update order.
func TestResolverPreservesOriginMergeOrder(t *testing.T) {
	m := &gatedMerger{mockMerger: newMockMerger(), release: make(chan struct{}), started: make(chan struct{}, 2)}
	r := NewResolver(m, testLogger())
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	origin := Origin{Scheme: "https", Host: "ordered.invalid", Port: 443}
	for _, path := range []string{"/api/alpha", "/api/bravo", "/api/charlie"} {
		r.ObservePath(origin, path)
	}
	select {
	case <-m.started:
	case <-time.After(3 * time.Second):
		t.Fatal("first merge did not start")
	}
	for _, path := range []string{"/api/delta", "/api/echo"} {
		r.ObservePath(origin, path)
	}
	select {
	case <-m.started:
		t.Fatal("same-origin merge bypassed the running merge")
	case <-time.After(30 * time.Millisecond):
	}
	close(m.release)
	deadline := time.Now().Add(3 * time.Second)
	for m.completed.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	calls := m.getMergeCalls()
	if len(calls) != 2 || !slices.Contains(calls[0].SourcePrefixes, "/api/alpha") || !slices.Contains(calls[1].SourcePrefixes, "/api/delta") {
		t.Fatalf("merge order changed: %+v", calls)
	}
	if m.peak.Load() != 1 {
		t.Fatalf("same-origin merges ran concurrently: %d", m.peak.Load())
	}
}

// Saturate every shard to verify backpressure, lossless draining, and shutdown.
func TestResolverBoundedMerges(t *testing.T) {
	for _, cancelWork := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%v", cancelWork), func(t *testing.T) {
			merger := &gatedMerger{mockMerger: newMockMerger(), release: make(chan struct{}), started: make(chan struct{}, mergeWorkers)}
			r := NewResolver(merger, testLogger())
			t.Cleanup(func() { _ = r.Close(context.Background()) })
			origins := make([][]Origin, mergeWorkers)
			for n, found := 0, 0; found < mergeWorkers*(mergeQueueSize+2); n++ {
				origin := Origin{Scheme: "https", Host: fmt.Sprintf("host-%d.invalid", n), Port: 443}
				for shard := range r.queues {
					if r.queue(origin) == &r.queues[shard] && len(origins[shard]) < mergeQueueSize+2 {
						origins[shard] = append(origins[shard], origin)
						found++
						break
					}
				}
			}
			observe := func(origin Origin) {
				for _, path := range []string{"/api/alpha", "/api/bravo", "/api/charlie"} {
					r.ObservePath(origin, path)
				}
			}
			// Occupy the workers before filling all bounded queues.
			for _, shard := range origins {
				observe(shard[0])
			}
			for range mergeWorkers {
				select {
				case <-merger.started:
				case <-time.After(3 * time.Second):
					t.Fatal("merge did not start")
				}
			}
			for _, shard := range origins {
				for _, origin := range shard[1 : mergeQueueSize+1] {
					observe(origin)
				}
			}
			blocked := make(chan struct{})
			go func() { observe(origins[0][mergeQueueSize+1]); close(blocked) }()
			select {
			case <-blocked:
				t.Fatal("full queue did not apply backpressure")
			case <-time.After(30 * time.Millisecond):
			}
			if cancelWork {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if merger.active.Load() != 0 {
					t.Fatal("database work survived shutdown")
				}
			} else {
				close(merger.release)
			}
			select {
			case <-blocked:
			case <-time.After(3 * time.Second):
				t.Fatal("producer remained blocked")
			}
			if !cancelWork {
				want := int32(mergeWorkers*(mergeQueueSize+1) + 1)
				deadline := time.Now().Add(3 * time.Second)
				for merger.completed.Load() != want && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if merger.completed.Load() != want {
					t.Fatalf("lost merges: completed %d, want %d", merger.completed.Load(), want)
				}
			}
			if merger.peak.Load() > mergeWorkers {
				t.Fatalf("unbounded merges: %d", merger.peak.Load())
			}
		})
	}
}

// Full normalization queues cannot outlive the recorder's admission deadline.
func TestResolverAdmissionHonorsCaptureContext(t *testing.T) {
	r := NewResolver(newMockMerger(), testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	origin := Origin{Scheme: "https", Host: "deadline.test", Port: 443}
	q := r.queue(origin)
	for range cap(q.slots) {
		q.slots <- struct{}{}
	}
	r.ObservePath(origin, "/api/alpha")
	r.ObservePath(origin, "/api/bravo")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- r.ObservePathContext(ctx, origin, "/api/charlie") }()
	select {
	case got := <-done:
		if got != "/api/charlie" {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("capture admission ignored cancellation")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal(ctx.Err())
	}
}

type retryingMerger struct {
	*mockMerger
	attempts atomic.Int32
	accepted chan struct{}
}

func (m *retryingMerger) MergeRecordings(ctx context.Context, o Origin, s []string, target string) (int, error) {
	if m.attempts.Add(1) == 1 {
		return 0, errors.New("lost SQL acknowledgement")
	}
	n, err := m.mockMerger.MergeRecordings(ctx, o, s, target)
	close(m.accepted)
	return n, err
}
func TestResolverRetainsFailedMergeIntent(t *testing.T) {
	m := &retryingMerger{mockMerger: newMockMerger(), accepted: make(chan struct{})}
	r := NewResolver(m, testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	o := Origin{Scheme: "http", Host: "retry.test", Port: 80}
	for _, path := range []string{"/api/alpha", "/api/bravo", "/api/charlie"} {
		r.ObservePath(o, path)
	}
	select {
	case <-m.accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("failed merge was discarded")
	}
	if m.attempts.Load() != 2 {
		t.Fatal(m.attempts.Load())
	}
}
func TestResolverMemoryIsBoundedWithoutSuccessfulCaptureWrites(t *testing.T) {
	r := NewResolver(newMockMerger(), testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	for i := 0; i < maxResolverOrigins*2; i++ {
		r.ObservePath(Origin{Scheme: "http", Host: fmt.Sprintf("origin-%d.test", i), Port: 80}, "/api/one")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.tries) > maxResolverOrigins || r.nodes > maxResolverNodes {
		t.Fatal(len(r.tries), r.nodes)
	}
	actual := 0
	for _, root := range r.tries {
		actual += root.nodeCount()
	}
	if actual != r.nodes {
		t.Fatal("invalid allocation accounting", actual, r.nodes)
	}
}
