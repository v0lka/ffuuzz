package corpus

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

// Compare a shared hot set with parallel reads larger than the leased cache.
func BenchmarkSnapshotBorrowConcurrent(b *testing.B) {
	for _, payload := range []int{4 << 10, 64 << 10} {
		for _, working := range []int{8, 256} {
			b.Run(fmt.Sprintf("payload=%d/working=%d", payload, working), func(b *testing.B) {
				s := testSnapshot(b, 1<<20)
				s.sealed = false
				for i := range working {
					if err := s.Append(context.Background(), snapshotSession(fmt.Sprint(i), payload)); err != nil {
						b.Fatal(err)
					}
				}
				s.Seal()
				for i := range min(working, 8) {
					_, release, err := s.Borrow(context.Background(), i)
					if err != nil {
						b.Fatal(err)
					}
					release()
				}
				var workers atomic.Int64
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					index := int(workers.Add(1)) * 61
					for pb.Next() {
						_, release, err := s.Borrow(context.Background(), index%working)
						if err != nil {
							b.Error(err)
							return
						}
						release()
						index++
					}
				})
				b.StopTimer()
				stats := s.Stats()
				b.ReportMetric(float64(stats.Loads)/float64(b.N), "loads/op")
				b.ReportMetric(float64(stats.PeakCachedBytes), "peak-cache-bytes")
			})
		}
	}
}

// Startup measurements include serialization and planning metadata, excluding source fixtures.
func BenchmarkSnapshotPrepare(b *testing.B) {
	for _, payload := range []int{4 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("payload=%d/sessions=1000", payload), func(b *testing.B) {
			seeds := make([]model.RecordingSession, 1000)
			for i := range seeds {
				seeds[i] = snapshotSession(fmt.Sprint(i), payload)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				s, err := NewSnapshot(model.DefaultStorageLimits())
				if err != nil {
					b.Fatal(err)
				}
				for _, seed := range seeds {
					if err := s.Append(context.Background(), seed); err != nil {
						_ = s.Close()
						b.Fatal(err)
					}
				}
				s.Seal()
				if err := s.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
