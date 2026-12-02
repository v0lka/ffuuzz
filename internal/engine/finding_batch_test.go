package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type testFindingBatchStore func(context.Context, []model.Finding, []model.Artifact) []error

func (s testFindingBatchStore) CreateBatchWithArtifacts(ctx context.Context, fs []model.Finding, as []model.Artifact) []error {
	return s(ctx, fs, as)
}

func TestFindingBatchAcknowledgementAndStop(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	p := newFindingBatcher(testFindingBatchStore(func(ctx context.Context, fs []model.Finding, as []model.Artifact) []error {
		if fs[0].ID != "accepted" || as[0].FindingID != "accepted" || ctx.Err() != nil {
			t.Error("handoff lost finding/receipt or inherited caller cancellation")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 10*time.Second {
			t.Error("unbounded commit window")
		}
		close(entered)
		<-release
		return make([]error, len(fs))
	}))
	t.Cleanup(p.CloseAndWait)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- p.Submit(ctx, model.Finding{ID: "accepted"}, model.Artifact{FindingID: "accepted"}) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("insert not handed off")
	}
	cancel()
	// Accepted success must still reach the worker so it can write the artifact.
	select {
	case err := <-result:
		t.Fatal("returned before commit outcome", err)
	default:
	}
	stopped := make(chan struct{})
	go func() { p.CloseAndWait(); close(stopped) }()
	<-p.closing
	if err := p.Submit(context.Background(), model.Finding{}, model.Artifact{}); err == nil {
		t.Fatal("new insert accepted during shutdown")
	}
	select {
	case <-stopped:
		t.Fatal("shutdown abandoned active transaction")
	default:
	}
	unblock()
	if err := <-result; err != nil {
		t.Fatal("accepted commit became a cancellation", err)
	}
	<-stopped
	p.CloseAndWait()
}

func TestFindingBatchPreAdmissionCancellation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	p := newFindingBatcher(testFindingBatchStore(func(_ context.Context, fs []model.Finding, _ []model.Artifact) []error {
		close(entered)
		<-release
		return make([]error, len(fs))
	}))
	t.Cleanup(p.CloseAndWait)
	first := make(chan error, 1)
	go func() { first <- p.Submit(context.Background(), model.Finding{}, model.Artifact{}) }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := p.Submit(ctx, model.Finding{}, model.Artifact{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("waiting worker did not cancel", err)
	}
	unblock()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestFindingBatchBoundsAndIndividualResults(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var mu sync.Mutex
	seen := make(map[string]bool)
	largest := 0
	sentinel := errors.New("receipt insert failed")
	p := newFindingBatcher(testFindingBatchStore(func(_ context.Context, fs []model.Finding, as []model.Artifact) []error {
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 {
			close(entered)
			<-release
		}
		largest = max(largest, len(fs))
		results := make([]error, len(fs))
		for i, f := range fs {
			if seen[f.ID] || as[i].FindingID != f.ID {
				t.Error("finding duplicated or receipt paired incorrectly", f.ID)
			}
			seen[f.ID] = true
			if f.ID == "7" {
				results[i] = sentinel
			}
		}
		return results
	}))
	t.Cleanup(p.CloseAndWait)
	var wg, ready sync.WaitGroup
	ready.Add(128)
	for i := range 128 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			ready.Done()
			err := p.Submit(context.Background(), model.Finding{ID: id}, model.Artifact{FindingID: id})
			if (i == 7 && !errors.Is(err, sentinel)) || (i != 7 && err != nil) {
				t.Error("per-finding outcome lost", i, err)
			}
		})
	}
	ready.Wait()
	<-entered
	unblock()
	wg.Wait()
	p.CloseAndWait()
	if len(seen) != 128 || largest < 2 || largest > 16 {
		t.Fatal("batch count bound lost", len(seen), largest)
	}
}

func TestFindingBatchRejectsMalformedAcknowledgement(t *testing.T) {
	p := newFindingBatcher(testFindingBatchStore(func(context.Context, []model.Finding, []model.Artifact) []error { return nil }))
	defer p.CloseAndWait()
	if err := p.Submit(context.Background(), model.Finding{}, model.Artifact{}); err == nil {
		t.Fatal("malformed adapter response implied success")
	}
}
