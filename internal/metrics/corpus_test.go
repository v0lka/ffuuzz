package metrics

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type recordingCountFunc func(context.Context) (int64, error)

func (f recordingCountFunc) Count(ctx context.Context) (int64, error) { return f(ctx) }

func corpusValue(t *testing.T, registry prometheus.Gatherer) float64 {
	t.Helper()
	rows, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.GetName() == "ffuuzz_corpus_size" {
			return row.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatal("storage-backed corpus gauge missing")
	return 0
}

// Restarts and different write paths are observed through the same committed count.
func TestCorpusSnapshotRefreshAndRuntimeIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		count, calls := int64(7), 0
		reader := recordingCountFunc(func(context.Context) (int64, error) { calls++; return count, nil })
		registry := RegistryWithCorpus(reader)
		if got := corpusValue(t, registry); got != 7 {
			t.Fatal("retained corpus missing on first scrape", got)
		}
		count = 9
		if got := corpusValue(t, registry); got != 7 || calls != 1 {
			t.Fatal("snapshot was not cached", got, calls)
		}
		time.Sleep(time.Second + time.Nanosecond)
		if got := corpusValue(t, registry); got != 9 {
			t.Fatal("committed import was not observed", got)
		}
		count = 0
		time.Sleep(time.Second + time.Nanosecond)
		if got := corpusValue(t, registry); got != 0 || calls != 3 {
			t.Fatal("deletion did not refresh the absolute count", got, calls)
		}
		other := RegistryWithCorpus(recordingCountFunc(func(context.Context) (int64, error) { return 12, nil }))
		if got := corpusValue(t, other); got != 12 || corpusValue(t, registry) != 0 {
			t.Fatal("runtime corpus snapshots leaked across databases", got)
		}
	})
}

// Concurrent collectors share one bounded read instead of competing for database capacity.
func TestCorpusConcurrentScrapesCoalesce(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	registry := RegistryWithCorpus(recordingCountFunc(func(ctx context.Context) (int64, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			return 4, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}))
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			if got := corpusValue(t, registry); got != 4 {
				t.Error("wrong shared snapshot", got)
			}
		})
	}
	<-entered
	close(release)
	workers.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent scrapes repeated the count", calls.Load())
	}
}

// A failed or invalid count cannot masquerade as zero or expose private storage errors.
func TestCorpusReadFailureIsBoundedRedactedAndRecoverable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fail, calls := true, 0
		registry := RegistryWithCorpus(recordingCountFunc(func(context.Context) (int64, error) {
			calls++
			if fail {
				return 0, errors.New("PRIVATE_DATABASE_PATH_AND_PASSWORD")
			}
			return 3, nil
		}))
		for range 2 {
			rows, err := registry.Gather()
			if err != nil {
				t.Fatal("source failure broke independent metrics", err)
			}
			for _, row := range rows {
				if row.GetName() == "ffuuzz_corpus_size" || row.GetName() == "ffuuzz_corpus_collection_success" && row.GetMetric()[0].GetGauge().GetValue() != 0 {
					t.Fatal("failed count was published as a measurement")
				}
			}
		}
		if calls != 1 {
			t.Fatal("failed scrapes caused a retry storm", calls)
		}
		fail = false
		time.Sleep(time.Second + time.Nanosecond)
		if got := corpusValue(t, registry); got != 3 {
			t.Fatal("storage recovery was not observed", got)
		}
		for _, counter := range []RecordingCounter{nil, recordingCountFunc(func(context.Context) (int64, error) { return -1, nil }),
			recordingCountFunc(func(ctx context.Context) (int64, error) { <-ctx.Done(); return 0, ctx.Err() })} {
			start := time.Now()
			if _, err := RegistryWithCorpus(counter).Gather(); err != nil || time.Since(start) > 3*time.Second {
				t.Fatal("invalid count did not fail within the read budget", err)
			}
		}
	})
}
