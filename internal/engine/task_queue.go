package engine

import (
	"context"
	"sync"
)

type taskNode struct {
	task SeedTask
	next int
}
type taskShard struct{ head, tail, count int }

// taskQueue partitions metadata by endpoint/session affinity. Idle workers
// steal from the busiest shard so a corpus with one hot endpoint still uses
// the whole worker pool. Payloads are borrowed after Pop, never in this queue.
// A fixed node pool bounds all shards together; empty shard capacity cannot
// accumulate. Buffered wakeups avoid per-task channel allocation/broadcasts.
// One campaign generator calls Push; each worker ID owns a single Pop loop.
type taskQueue struct {
	mu          sync.Mutex
	nodes       []taskNode
	shards      []taskShard
	free, count int
	closed      bool
	waiting     []bool
	wake        []chan struct{}
	space, done chan struct{}
	nextWaiter  int
}

func newTaskQueue(workers, capacity int) *taskQueue {
	workers = max(1, workers)
	capacity = max(1, capacity)
	q := &taskQueue{nodes: make([]taskNode, capacity), shards: make([]taskShard, workers), waiting: make([]bool, workers), wake: make([]chan struct{}, workers), space: make(chan struct{}, 1), done: make(chan struct{})}
	for i := range q.nodes {
		q.nodes[i].next = i + 1
	}
	q.nodes[len(q.nodes)-1].next = -1
	for i := range q.shards {
		q.shards[i].head = -1
		q.shards[i].tail = -1
		q.wake[i] = make(chan struct{}, 1)
	}
	return q
}

func (q *taskQueue) shard(task SeedTask) int {
	h := uint64(14695981039346656037)
	add := func(value string) {
		for i := range len(value) {
			h ^= uint64(value[i])
			h *= 1099511628211
		}
	}
	if task.SessionMode {
		add(task.Session.ID)
	} else {
		add(task.TargetEndpoint.Method)
		add("|")
		add(task.TargetEndpoint.Path)
	}
	return int(h % uint64(len(q.shards)))
}

func (q *taskQueue) wakeLocked(preferred int) {
	for offset := range len(q.shards) + 1 {
		i := preferred
		if offset > 0 {
			i = (q.nextWaiter + offset - 1) % len(q.shards)
		}
		if !q.waiting[i] {
			continue
		}
		q.waiting[i] = false
		q.nextWaiter = (i + 1) % len(q.shards)
		select {
		case q.wake[i] <- struct{}{}:
		default:
		}
		return
	}
}

func (q *taskQueue) Push(ctx context.Context, task SeedTask) bool {
	shard := q.shard(task)
	for {
		if ctx.Err() != nil {
			return false
		}
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return false
		}
		if q.free >= 0 {
			i := q.free
			q.free = q.nodes[i].next
			q.nodes[i] = taskNode{task: task, next: -1}
			s := &q.shards[shard]
			if s.tail >= 0 {
				q.nodes[s.tail].next = i
			} else {
				s.head = i
			}
			s.tail = i
			s.count++
			q.count++
			q.wakeLocked(shard)
			q.mu.Unlock()
			return true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-q.done:
			return false
		case <-q.space:
		}
	}
}

func (q *taskQueue) Pop(ctx context.Context, worker int) (SeedTask, bool) {
	worker %= len(q.shards)
	for {
		q.mu.Lock()
		q.waiting[worker] = false
		if ctx.Err() != nil {
			if q.count > 0 {
				q.wakeLocked(worker)
			}
			q.mu.Unlock()
			return SeedTask{}, false
		}
		if q.count > 0 {
			chosen := worker
			if q.shards[chosen].count == 0 {
				for i, s := range q.shards {
					if s.count > q.shards[chosen].count {
						chosen = i
					}
				}
			}
			s := &q.shards[chosen]
			i := s.head
			node := q.nodes[i]
			s.head = node.next
			s.count--
			if s.count == 0 {
				s.tail = -1
			}
			q.nodes[i] = taskNode{next: q.free}
			q.free = i
			q.count--
			select {
			case q.space <- struct{}{}:
			default:
			}
			q.mu.Unlock()
			return node.task, true
		}
		if q.closed {
			q.mu.Unlock()
			return SeedTask{}, false
		}
		q.waiting[worker] = true
		q.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-q.done:
		case <-q.wake[worker]:
		}
	}
}

func (q *taskQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		close(q.done)
	}
}

func (w *Worker) runQueue(ctx context.Context, q *taskQueue) {
	for {
		task, ok := q.Pop(ctx, w.id)
		if !ok {
			return
		}
		w.processTask(ctx, task)
	}
}
