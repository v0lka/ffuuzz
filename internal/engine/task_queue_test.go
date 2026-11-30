package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/endpoint"
)

func queueTask(id int64) SeedTask {
	return SeedTask{MutationSeed: id, TargetEndpoint: endpoint.NewKey("POST", "/one")}
}

func TestTaskQueueAffinityFIFOAndStealing(t *testing.T) {
	q := newTaskQueue(4, 10)
	ctx := context.Background()
	for i := range 10 {
		if !q.Push(ctx, queueTask(int64(i))) {
			t.Fatal("push")
		}
	}
	shard := q.shard(queueTask(0))
	// Same endpoint keeps FIFO within its shard, including steals.
	for i := range 10 {
		worker := shard
		if i%2 == 1 {
			worker = (shard + 1) % 4
		}
		task, ok := q.Pop(ctx, worker)
		if !ok || task.MutationSeed != int64(i) {
			t.Fatal(task, ok)
		}
	}
	q.Close()
	q.Close()
	if _, ok := q.Pop(ctx, 0); ok {
		t.Fatal("closed queue produced a task")
	}
	if q.Push(ctx, queueTask(11)) {
		t.Fatal("push after close")
	}
}

func TestTaskQueueHotEndpointWakesWholePool(t *testing.T) {
	q := newTaskQueue(4, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	arrived := make(chan int, 4)
	unblock := make(chan struct{})
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			if _, ok := q.Pop(ctx, worker); ok {
				arrived <- worker
				<-unblock
			}
		})
	}
	for i := range 4 {
		if !q.Push(ctx, queueTask(int64(i))) {
			t.Fatal("push")
		}
	}
	for range 4 {
		select {
		case <-arrived:
		case <-ctx.Done():
			close(unblock)
			q.Close()
			wg.Wait()
			t.Fatal("one endpoint stalled pool")
		}
	}
	close(unblock)
	q.Close()
	wg.Wait()
}

func TestTaskQueueBoundedConcurrentDrainWithoutLoss(t *testing.T) {
	q := newTaskQueue(8, 16)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var mu sync.Mutex
	seen := make([]bool, 10000)
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for {
				task, ok := q.Pop(ctx, worker)
				if !ok {
					return
				}
				mu.Lock()
				if seen[task.MutationSeed] {
					t.Error("duplicate task")
				}
				seen[task.MutationSeed] = true
				mu.Unlock()
			}
		})
	}
	for i := range len(seen) {
		task := queueTask(int64(i))
		if i%2 == 1 {
			task.TargetEndpoint = endpoint.NewKey("GET", "/other")
		}
		if !q.Push(ctx, task) {
			t.Error("queue stalled")
			break
		}
		q.mu.Lock()
		if q.count > 16 {
			t.Error("queue exceeded global capacity")
		}
		q.mu.Unlock()
	}
	q.Close()
	wg.Wait()
	for i, ok := range seen {
		if !ok {
			t.Fatalf("lost task %d", i)
		}
	}
}

func TestTaskQueueBlockedPushDeadlineCancellationAndClose(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "close"} {
		t.Run(mode, func(t *testing.T) {
			q := newTaskQueue(1, 1)
			if !q.Push(context.Background(), queueTask(0)) {
				t.Fatal("push")
			}
			var ctx context.Context
			var cancel context.CancelFunc
			if mode == "deadline" {
				ctx, cancel = context.WithTimeout(context.Background(), 5*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			done := make(chan bool, 1)
			go func() { done <- q.Push(ctx, queueTask(1)) }()
			switch mode {
			case "cancel":
				cancel()
			case "close":
				q.Close()
			}
			select {
			case accepted := <-done:
				if accepted {
					t.Fatal("accepted after stop")
				}
			case <-time.After(time.Second):
				t.Fatal("push stuck")
			}
			q.Close()
			if task, ok := q.Pop(context.Background(), 0); !ok || task.MutationSeed != 0 {
				t.Fatal("closed queue did not drain")
			}
		})
	}
	q := newTaskQueue(1, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := q.Pop(ctx, 0); ok {
		t.Fatal("cancelled pop")
	}
}

func BenchmarkTaskQueue(b *testing.B) {
	q := newTaskQueue(8, 16)
	ctx := context.Background()
	task := queueTask(0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q.Push(ctx, task)
		q.Pop(ctx, i%8)
	}
}
