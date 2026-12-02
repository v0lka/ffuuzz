package corpus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func snapshotSession(id string, bytes int) model.RecordingSession {
	return model.RecordingSession{SchemaVersion: 1, ID: id, CreatedAt: time.Unix(100, 0).UTC(), Target: model.TargetInfo{Scheme: "https", Host: "example.invalid", Port: 443, Path: "/items"}, Entries: []model.Exchange{{RequestID: id, DurationMs: 20, Request: model.RequestData{Method: "POST", Path: "/items", Query: "q=secret", Headers: map[string][]string{"Authorization": {"secret"}}, BodyB64: strings.Repeat("A", bytes), SchemaHints: []model.ParameterHint{{Name: "q", Location: "query", Type: "string"}}}, Response: model.ResponseData{Status: 201, BodyB64: "e30="}}}}
}

func testSnapshot(t testing.TB, cacheBytes int64, sessions ...model.RecordingSession) *Snapshot {
	t.Helper()
	l := model.DefaultStorageLimits()
	l.CorpusCacheBytes = cacheBytes
	s, err := NewSnapshot(l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, session := range sessions {
		if err := s.Append(context.Background(), session); err != nil {
			t.Fatal(err)
		}
	}
	s.Seal()
	return s
}

func TestSnapshotRetainsExactPayloadAndCompactPlanningMetadata(t *testing.T) {
	original := snapshotSession("one", 4096)
	want, _ := json.Marshal(original)
	s := testSnapshot(t, 8192, original, snapshotSession("two", 0))
	original.Entries[0].Request.Headers["Authorization"][0] = "changed"
	original.Entries[0].Request.BodyB64 = "changed"
	idx := s.Index()
	if len(idx) != 2 || idx[0].ID != "one" || idx[1].ID != "two" {
		t.Fatal("recording order changed")
	}
	ex := idx[0].Entries[0]
	if ex.Request.BodyB64 != "" || ex.Request.Headers != nil || ex.Request.SchemaHints != nil || ex.Request.Query != "" || ex.Response.BodyB64 != "" || ex.ReplayState != nil {
		t.Fatal("payload retained in index")
	}
	got, release, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	encoded, _ := json.Marshal(got)
	if string(encoded) != string(want) {
		t.Fatal("snapshot changed captured payload")
	}
	var full model.RecordingSession
	if err := json.Unmarshal(want, &full); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(RecordedStatuses([]model.RecordingSession{full, snapshotSession("two", 0)}), RecordedStatuses(idx)) {
		t.Fatal("recorded baseline changed")
	}
	if stats := s.Stats(); stats.Loads != 1 || stats.Sessions != 2 || stats.Exchanges != 2 {
		t.Fatal("snapshot accounting changed", stats)
	}
}

func TestSnapshotLeasesWaitCancelAndShare(t *testing.T) {
	a, b := snapshotSession("a", 4096), snapshotSession("b", 4096)
	data, _ := json.Marshal(a)
	s := testSnapshot(t, int64(len(data)), a, b)
	_, releaseA, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, releaseShared, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := s.Borrow(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if s.Stats().CacheHits != 1 || s.Stats().Waits == 0 || s.Stats().Loads != 1 {
		t.Fatal(s.Stats())
	}
	releaseA()
	releaseA() // release must be idempotent
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if _, _, err := s.Borrow(ctx2, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shared lease evicted", err)
	}
	releaseShared()
	_, releaseB, err := s.Borrow(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	releaseB()
	stats := s.Stats()
	if stats.CachedSessions != 1 || stats.PeakCachedBytes > stats.CacheLimitBytes || stats.Loads != 2 {
		t.Fatal(stats)
	}
}

func TestSnapshotOversizeSessionIsExclusiveAndReleased(t *testing.T) {
	s := testSnapshot(t, 100, snapshotSession("large", 4096), snapshotSession("small", 0))
	_, release, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, shared, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Stats().CachedSessions != 1 || s.Stats().Loads != 1 {
		t.Fatal(s.Stats())
	}
	release()
	if s.Stats().CachedBytes == 0 {
		t.Fatal("active shared session removed")
	}
	shared()
	if s.Stats().CachedBytes != 0 {
		t.Fatal("oversize data retained")
	}
	_, next, err := s.Borrow(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	next()
}

func TestSnapshotIntegrityCloseAndInvalidAccess(t *testing.T) {
	s := testSnapshot(t, 4096, snapshotSession("a", 0))
	if _, _, err := s.Borrow(context.Background(), -1); err == nil {
		t.Fatal("invalid index accepted")
	}
	if _, err := s.file.(*os.File).WriteAt([]byte("X"), 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Borrow(context.Background(), 0); !errors.Is(err, ErrSnapshotCorrupt) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Borrow(context.Background(), 0); !errors.Is(err, ErrSnapshotClosed) {
		t.Fatal(err)
	}
	if !s.Stats().Closed || s.Stats().CachedBytes != 0 {
		t.Fatal(s.Stats())
	}
}

func TestSnapshotCloseWakesWaitingBorrower(t *testing.T) {
	s := testSnapshot(t, 1, snapshotSession("a", 0), snapshotSession("b", 0))
	_, release, err := s.Borrow(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, _, err := s.Borrow(context.Background(), 1); done <- err }()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrSnapshotClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("borrow stuck after close")
	}
	release() // a valid lease can finish after closure without touching the LRU
}

func TestSnapshotLimitsAndConcurrentEviction(t *testing.T) {
	l := model.DefaultStorageLimits()
	l.CorpusBytes = 10
	s, err := NewSnapshot(l)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Append(context.Background(), model.RecordingSession{}); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("empty metadata escaped quota", err)
	}
	sessions := make([]model.RecordingSession, 150)
	for i := range sessions {
		sessions[i] = snapshotSession(fmt.Sprint(i), 10)
	}
	concurrent := testSnapshot(t, 4096, sessions...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 150 {
				index := (i + worker) % len(sessions)
				got, release, err := concurrent.Borrow(ctx, index)
				if err != nil {
					t.Error(err)
					return
				}
				if got.ID != sessions[index].ID {
					t.Error("wrong session")
				}
				release()
			}
		})
	}
	wg.Wait()
	if st := concurrent.Stats(); st.PeakCachedBytes > st.CacheLimitBytes || st.CachedSessions > maxCachedSessions {
		t.Fatal(st)
	}
}

type streamTestReader struct {
	mockRecordingReader
	sessions []model.RecordingSession
	err      error
	calls    int
}

func (r *streamTestReader) VisitCorpusWithin(_ context.Context, _ []string, _ model.StorageLimits, visit func(model.RecordingSession) error) error {
	r.calls++
	for _, session := range r.sessions {
		if err := visit(session); err != nil {
			return err
		}
	}
	return r.err
}

func TestOpenSourceStreamingFallbackAndFailure(t *testing.T) {
	a, b := snapshotSession("a", 0), snapshotSession("b", 0)
	ids := []string{"b", "missing", "a", "b"}
	fallback := &mockRecordingReader{sessions: map[string]*model.RecordingSession{"a": &a, "b": &b}}
	mgr := NewManager(fallback, zerolog.Nop())
	s, err := mgr.OpenSource(context.Background(), ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if ids := []string{s.Index()[0].ID, s.Index()[1].ID, s.Index()[2].ID}; !reflect.DeepEqual(ids, []string{"b", "a", "b"}) {
		t.Fatal(ids)
	}
	r := &streamTestReader{sessions: []model.RecordingSession{a, b}}
	mgr = NewManager(r, zerolog.Nop())
	visited := 0
	streamed, err := mgr.OpenSource(context.Background(), ids, func(model.RecordingSession) error { visited++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	_ = streamed.Close()
	if visited != 2 || r.calls != 1 {
		t.Fatal("did not stream exactly once")
	}
	want := errors.New("visitor failed")
	if result, err := mgr.OpenSource(context.Background(), ids, func(model.RecordingSession) error { return want }); result != nil || !errors.Is(err, want) {
		t.Fatal(result, err)
	}
	r.err = want
	if result, err := mgr.OpenSource(context.Background(), ids, nil); result != nil || !errors.Is(err, want) {
		t.Fatal(result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := mgr.OpenSource(ctx, ids, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func BenchmarkSnapshotBorrow(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		for _, working := range []int{16, 256} {
			b.Run(fmt.Sprintf("sessions=%d/working=%d", count, working), func(b *testing.B) {
				s := testSnapshot(b, 1<<20)
				// Build before sealing for benchmark fixtures only.
				s.sealed = false
				for i := range count {
					if err := s.Append(context.Background(), snapshotSession(fmt.Sprint(i), 4096)); err != nil {
						b.Fatal(err)
					}
				}
				s.Seal()
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					_, release, err := s.Borrow(context.Background(), i%working)
					if err != nil {
						b.Fatal(err)
					}
					release()
				}
				b.ReportMetric(float64(s.Stats().PeakCachedBytes), "peak-cache-bytes")
			})
		}
	}
}

// Retained Go heap for the source alone after GC, excluding planner,
// dictionary, mutation copies, response bodies and the OS filesystem cache.
// Run with -benchtime=1x: this deliberately measures resident source state,
// rather than treating cumulative allocation bytes as retained memory.
func BenchmarkCorpusRetention(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		for _, lazy := range []bool{false, true} {
			b.Run(fmt.Sprintf("sessions=%d/lazy=%t", count, lazy), func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					runtime.GC()
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					var source Source
					b.StartTimer()
					if lazy {
						limits := model.DefaultStorageLimits()
						limits.CorpusCacheBytes = 1 << 20
						s, err := NewSnapshot(limits)
						if err != nil {
							b.Fatal(err)
						}
						for n := range count {
							if err := s.Append(context.Background(), snapshotSession(fmt.Sprint(n), 4096)); err != nil {
								_ = s.Close()
								b.Fatal(err)
							}
						}
						s.Seal()
						source = s
						for n := range 16 {
							_, release, err := s.Borrow(context.Background(), n)
							if err != nil {
								b.Fatal(err)
							}
							release()
						}
					} else {
						sessions := make([]model.RecordingSession, count)
						for n := range sessions {
							sessions[n] = snapshotSession(fmt.Sprint(n), 4096)
						}
						source = MemorySource{Sessions: sessions}
					}
					b.StopTimer()
					runtime.GC()
					runtime.ReadMemStats(&after)
					b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "retained-heap-bytes")
					b.ReportMetric(float64(source.Stats().SnapshotBytes), "snapshot-bytes")
					b.ReportMetric(float64(source.Stats().CachedBytes), "cached-bytes")
					runtime.KeepAlive(source)
					if err := source.Close(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestSnapshotExchangeAndCacheEntryLimits(t *testing.T) {
	limits := model.DefaultStorageLimits()
	limits.CorpusExchanges = 1
	s, err := NewSnapshot(limits)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Append(context.Background(), snapshotSession("one", 0)); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(context.Background(), snapshotSession("two", 0)); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal(err)
	}
	sessions := make([]model.RecordingSession, 150)
	for i := range sessions {
		sessions[i] = snapshotSession(fmt.Sprint(i), 0)
	}
	bounded := testSnapshot(t, 1<<20, sessions...)
	for i := range sessions {
		_, release, err := bounded.Borrow(context.Background(), i)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	if bounded.Stats().CachedSessions != maxCachedSessions {
		t.Fatal(bounded.Stats())
	}
}
