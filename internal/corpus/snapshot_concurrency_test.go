package corpus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Gate positional reads without holding the snapshot's metadata mutex.
type gatedSnapshotStorage struct {
	snapshotStorage
	gate    <-chan struct{}
	blocked map[int64]bool
	entered chan int64
	reads   atomic.Int64
}

func (s *gatedSnapshotStorage) ReadAt(data []byte, offset int64) (int, error) {
	s.reads.Add(1)
	if s.blocked == nil || s.blocked[offset] {
		s.entered <- offset
		<-s.gate
	}
	return s.snapshotStorage.ReadAt(data, offset)
}

func gateSnapshot(t *testing.T, snapshot *Snapshot, blocked map[int64]bool) (*gatedSnapshotStorage, func()) {
	t.Helper()
	gate := make(chan struct{})
	storage := &gatedSnapshotStorage{snapshotStorage: snapshot.file, gate: gate,
		blocked: blocked, entered: make(chan int64, 16)}
	snapshot.file = storage
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return storage, release
}

type snapshotBorrowResult struct {
	session model.RecordingSession
	release func()
	err     error
}

func borrowAsync(snapshot *Snapshot, ctx context.Context, index int) <-chan snapshotBorrowResult {
	done := make(chan snapshotBorrowResult, 1)
	go func() {
		session, release, err := snapshot.Borrow(ctx, index)
		done <- snapshotBorrowResult{session, release, err}
	}()
	return done
}

func awaitBorrow(t *testing.T, result <-chan snapshotBorrowResult) snapshotBorrowResult {
	t.Helper()
	select {
	case got := <-result:
		if got.release != nil {
			t.Cleanup(got.release)
		}
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("borrow did not respond while another read was blocked")
		return snapshotBorrowResult{}
	}
}

func awaitRead(t *testing.T, storage *gatedSnapshotStorage) {
	t.Helper()
	select {
	case <-storage.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("read did not start")
	}
}

// Cache hits, telemetry and canceled observers stay responsive during a cold read.
func TestSnapshotColdLoadDoesNotBlockHotLeaseOrObserver(t *testing.T) {
	s := testSnapshot(t, 1<<20, snapshotSession("hot", 4096), snapshotSession("cold", 4096))
	_, release, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	release()
	storage, unblock := gateSnapshot(t, s, map[int64]bool{s.slots[1].offset: true})
	loading := borrowAsync(s, context.Background(), 1)
	awaitRead(t, storage)

	hot := awaitBorrow(t, borrowAsync(s, context.Background(), 0))
	if hot.err != nil || hot.session.ID != "hot" {
		t.Fatal(hot.err, hot.session.ID)
	}
	hot.release()
	stats := make(chan model.CorpusStats, 1)
	go func() { stats <- s.Stats() }()
	select {
	case current := <-stats:
		if current.Loads != 1 || current.CacheHits != 1 {
			t.Fatal(current)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("statistics blocked on a disk read")
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiter := borrowAsync(s, ctx, 1)
	cancel()
	if got := awaitBorrow(t, waiter); !errors.Is(got.err, context.Canceled) {
		t.Fatal(got.err)
	}
	unblock()
	if got := awaitBorrow(t, loading); got.err != nil || got.session.ID != "cold" {
		t.Fatal(got.err)
	}
	if storage.reads.Load() != 1 {
		t.Fatal("duplicate cold load", storage.reads.Load())
	}
}

// The same pending example is decoded once and shared after it becomes ready.
func TestSnapshotConcurrentMissesShareOneLoad(t *testing.T) {
	s := testSnapshot(t, 1<<20, snapshotSession("one", 4096))
	storage, unblock := gateSnapshot(t, s, nil)
	results := make([]<-chan snapshotBorrowResult, 12)
	for i := range results {
		results[i] = borrowAsync(s, context.Background(), 0)
	}
	awaitRead(t, storage)
	unblock()
	for _, result := range results {
		got := awaitBorrow(t, result)
		if got.err != nil || got.session.ID != "one" {
			t.Fatal(got.err)
		}
		got.release()
	}
	if storage.reads.Load() != 1 || s.Stats().Loads != 1 || s.Stats().CacheHits != 11 {
		t.Fatal("concurrent misses duplicated input buffers", storage.reads.Load(), s.Stats())
	}
}

// Pending loads consume the same byte budget, including the exclusive oversized case.
func TestSnapshotLoadReservationsRespectBytesAndCancellation(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		name := "within-budget"
		if oversized {
			name = "oversized"
		}
		t.Run(name, func(t *testing.T) {
			first, second := snapshotSession("one", 4096), snapshotSession("two", 4096)
			data, _ := json.Marshal(first)
			budget := int64(len(data))
			if oversized {
				budget = 1
			}
			s := testSnapshot(t, budget, first, second)
			storage, unblock := gateSnapshot(t, s, map[int64]bool{0: true})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pending := borrowAsync(s, ctx, 0)
			awaitRead(t, storage)
			observer, stop := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer stop()
			if got := awaitBorrow(t, borrowAsync(s, observer, 1)); !errors.Is(got.err, context.DeadlineExceeded) {
				t.Fatal("another read bypassed the reserved byte budget", got.err)
			}
			if storage.reads.Load() != 1 || s.Stats().CachedBytes != 0 {
				t.Fatal("pending bytes became cached data")
			}
			cancel()
			unblock()
			if got := awaitBorrow(t, pending); !errors.Is(got.err, context.Canceled) {
				t.Fatal(got.err)
			}
			got := awaitBorrow(t, borrowAsync(s, context.Background(), 1))
			if got.err != nil || got.session.ID != "two" {
				t.Fatal("canceled load retained its reservation", got.err)
			}
			got.release()
			if s.Stats().Loads != 1 {
				t.Fatal(s.Stats())
			}
		})
	}
}

// Distinct cold reads overlap, but their count remains independent of worker count.
func TestSnapshotConcurrentLoadLimit(t *testing.T) {
	seeds := make([]model.RecordingSession, maxSnapshotLoads+1)
	for i := range seeds {
		seeds[i] = snapshotSession("seed", 4096)
	}
	s := testSnapshot(t, 1<<20, seeds...)
	storage, unblock := gateSnapshot(t, s, nil)
	results := make([]<-chan snapshotBorrowResult, maxSnapshotLoads)
	for i := range results {
		results[i] = borrowAsync(s, context.Background(), i)
		awaitRead(t, storage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if got := awaitBorrow(t, borrowAsync(s, ctx, maxSnapshotLoads)); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatal("load count exceeded its limit", got.err)
	}
	if storage.reads.Load() != int64(maxSnapshotLoads) {
		t.Fatal(storage.reads.Load())
	}
	unblock()
	for _, result := range results {
		got := awaitBorrow(t, result)
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.release()
	}
	if current := s.Stats(); current.Loads != int64(maxSnapshotLoads) || current.PeakCachedBytes > current.CacheLimitBytes {
		t.Fatal(current)
	}
}

// Closing immediately wakes waiters; a read finishing later cannot repopulate the cache.
func TestSnapshotCloseDuringColdLoad(t *testing.T) {
	s := testSnapshot(t, 1, snapshotSession("one", 4096), snapshotSession("two", 4096))
	storage, unblock := gateSnapshot(t, s, nil)
	pending := borrowAsync(s, context.Background(), 0)
	awaitRead(t, storage)
	waiter := borrowAsync(s, context.Background(), 1)
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close blocked on decoding")
	}
	if got := awaitBorrow(t, waiter); !errors.Is(got.err, ErrSnapshotClosed) {
		t.Fatal(got.err)
	}
	unblock()
	if got := awaitBorrow(t, pending); !errors.Is(got.err, ErrSnapshotClosed) {
		t.Fatal(got.err)
	}
	if current := s.Stats(); !current.Closed || current.Loads != 0 || current.CachedBytes != 0 {
		t.Fatal(current)
	}
	if len(s.loading) != 0 || s.loadingBytes != 0 {
		t.Fatal("closed load retained a reservation")
	}
}

// A canceled loader releases ownership; another caller can still load the sealed input.
func TestSnapshotCanceledLoaderDoesNotCancelSharedWaiter(t *testing.T) {
	s := testSnapshot(t, 1<<20, snapshotSession("one", 4096))
	storage, unblock := gateSnapshot(t, s, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	owner := borrowAsync(s, ctx, 0)
	awaitRead(t, storage)
	waiter := borrowAsync(s, context.Background(), 0)
	cancel()
	unblock()
	if got := awaitBorrow(t, owner); !errors.Is(got.err, context.Canceled) {
		t.Fatal(got.err)
	}
	if got := awaitBorrow(t, waiter); got.err != nil || got.session.ID != "one" {
		t.Fatal(got.err)
	}
	if s.Stats().Loads != 1 || storage.reads.Load() != 2 {
		t.Fatal(s.Stats(), storage.reads.Load())
	}
}

// Corrupt data cannot keep capacity reserved or suppress an unrelated healthy example.
func TestSnapshotCorruptLoadReleasesReservation(t *testing.T) {
	first, second := snapshotSession("one", 4096), snapshotSession("two", 4096)
	data, _ := json.Marshal(first)
	s := testSnapshot(t, int64(len(data)), first, second)
	if _, err := s.file.(*os.File).WriteAt([]byte("X"), 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Borrow(context.Background(), 0); !errors.Is(err, ErrSnapshotCorrupt) {
		t.Fatal(err)
	}
	got := awaitBorrow(t, borrowAsync(s, context.Background(), 1))
	if got.err != nil || got.session.ID != "two" {
		t.Fatal(got.err)
	}
	if s.Stats().Loads != 1 || len(s.loading) != 0 || s.loadingBytes != 0 {
		t.Fatal("corrupt load retained capacity")
	}
}

// Pending entries share the entry-count limit with pinned, already decoded sessions.
func TestSnapshotLoadReservationsRespectEntryCount(t *testing.T) {
	seeds := make([]model.RecordingSession, maxCachedSessions+1)
	for i := range seeds {
		seeds[i] = snapshotSession("seed", 0)
	}
	s := testSnapshot(t, 1<<20, seeds...)
	var releaseFirst func()
	for i := range maxCachedSessions - 1 {
		_, release, err := s.Borrow(context.Background(), i)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		if i == 0 {
			releaseFirst = release
		}
	}
	storage, unblock := gateSnapshot(t, s, map[int64]bool{s.slots[maxCachedSessions-1].offset: true})
	pending := borrowAsync(s, context.Background(), maxCachedSessions-1)
	awaitRead(t, storage)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if got := awaitBorrow(t, borrowAsync(s, ctx, maxCachedSessions)); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatal("pending entry bypassed the entry-count limit", got.err)
	}
	if storage.reads.Load() != 1 {
		t.Fatal("read started without an entry reservation")
	}
	unblock()
	if got := awaitBorrow(t, pending); got.err != nil {
		t.Fatal(got.err)
	}
	releaseFirst()
	if got := awaitBorrow(t, borrowAsync(s, context.Background(), maxCachedSessions)); got.err != nil {
		t.Fatal(got.err)
	}
	if current := s.Stats(); current.CachedSessions != maxCachedSessions {
		t.Fatal(current)
	}
}
