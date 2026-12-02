package operations

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Shared database work survives an observer cancellation and is joined by shutdown.
func TestSharedStatisticsObserverCancellationAndShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprint(shutdown), func(t *testing.T) {
			s := NewEphemeral(Config{})
			defer func() { _ = s.Close(context.Background()) }()
			var cache campaignStatisticsCache
			started, release := make(chan struct{}), make(chan struct{})
			var loads atomic.Int32
			load := func(ctx context.Context) ([]byte, error) {
				loads.Add(1)
				close(started)
				select {
				case <-release:
					return []byte("snapshot"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := make(chan error, 1)
			go func() { _, err := cache.read(ctx, "campaign", s.coordinator, load); first <- err }()
			<-started
			cancel()
			if err := <-first; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			second := make(chan error, 1)
			go func() { _, err := cache.read(context.Background(), "campaign", s.coordinator, load); second <- err }()
			if shutdown {
				closed, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				if err := s.Close(closed); err != nil {
					t.Fatal(err)
				}
				if err := <-second; !errors.Is(err, context.Canceled) && PublicError(err).Code != "UNAVAILABLE" {
					t.Fatal(err)
				}
			} else {
				close(release)
				if err := <-second; err != nil {
					t.Fatal(err)
				}
			}
			if loads.Load() != 1 {
				t.Fatal("observers repeated the read", loads.Load())
			}
		})
	}
}

// A preceding run's in-flight read cannot overwrite a new command's observation.
func TestStatisticsInvalidationFencesOldLoad(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	var cache campaignStatisticsCache
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	oldResult := make(chan []byte, 1)
	go func() {
		defer close(done)
		value, _ := cache.read(context.Background(), "campaign", s.coordinator, func(context.Context) ([]byte, error) { close(started); <-release; return []byte("old"), nil })
		oldResult <- value
	}()
	<-started
	cache.invalidate("campaign")
	value, err := cache.read(context.Background(), "campaign", s.coordinator, func(context.Context) ([]byte, error) { return []byte("new"), nil })
	if err != nil || string(value) != "new" {
		t.Fatal(string(value), err)
	}
	close(release)
	<-done
	if value := <-oldResult; string(value) != "new" {
		t.Fatal("invalidated observer received old data", string(value))
	}
	value, err = cache.read(context.Background(), "campaign", s.coordinator, func(context.Context) ([]byte, error) { t.Error("fresh cache missed"); return nil, nil })
	if err != nil || string(value) != "new" {
		t.Fatal("old load replaced current data", string(value), err)
	}
}

// Expiry, errors and capacity limits do not retain unbounded campaign history.
func TestStatisticsCacheExpiryErrorsAndBounds(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	var cache campaignStatisticsCache
	want := errors.New("read failed")
	for range 2 {
		if _, err := cache.read(context.Background(), "error", s.coordinator, func(context.Context) ([]byte, error) { return nil, want }); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	for i := range statisticsMaxEntries + 1 {
		if _, err := cache.read(context.Background(), fmt.Sprint(i), s.coordinator, func(context.Context) ([]byte, error) { return []byte("small"), nil }); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.Lock()
	if len(cache.entries) > statisticsMaxEntries || cache.bytes > statisticsMaxBytes {
		t.Fatal("unbounded cache")
	}
	cache.entries["expire"] = statisticsEntry{[]byte("stale"), time.Now().Add(-time.Second)}
	cache.bytes += len("stale")
	cache.mu.Unlock()
	if data, err := cache.read(context.Background(), "expire", s.coordinator, func(context.Context) ([]byte, error) { return []byte("fresh"), nil }); err != nil || string(data) != "fresh" {
		t.Fatal(string(data), err)
	}
	for i := range 2 {
		if _, err := cache.read(context.Background(), fmt.Sprint("large", i), s.coordinator, func(context.Context) ([]byte, error) { return make([]byte, statisticsMaxBytes*3/4), nil }); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.bytes > statisticsMaxBytes || len(cache.entries) > statisticsMaxEntries {
		t.Fatal("byte budget exceeded", cache.bytes)
	}
}

// Public callers may edit their result without modifying another subscriber's view.
func TestCampaignStatisticsViewsAreIndependent(t *testing.T) {
	c := model.Campaign{ID: canonicalCampaignID, Status: model.CampaignRunning}
	s := NewEphemeral(Config{Campaigns: rateCampaignStore{campaign: c}, Findings: rateFindingStore{}})
	defer func() { _ = s.Close(context.Background()) }()
	first, err := s.CampaignStatistics(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	first.Status = model.CampaignFailed
	second, err := s.CampaignStatistics(context.Background(), c.ID)
	if err != nil || second.Status != model.CampaignRunning {
		t.Fatal("subscriber changed the shared snapshot", second, err)
	}
}

// Distinct slow campaigns cannot create an unbounded number of shared readers.
func TestStatisticsLoadAdmissionIsBounded(t *testing.T) {
	service := NewEphemeral(Config{})
	started := make(chan struct{}, statisticsMaxLoads)
	results := make(chan error, statisticsMaxLoads)
	load := func(ctx context.Context) ([]byte, error) { started <- struct{}{}; <-ctx.Done(); return nil, ctx.Err() }
	var cache campaignStatisticsCache
	for i := range statisticsMaxLoads {
		go func(id int) {
			_, err := cache.read(context.Background(), fmt.Sprint(id), service.coordinator, load)
			results <- err
		}(i)
	}
	for range statisticsMaxLoads {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("shared readers did not start")
		}
	}
	if _, err := cache.read(context.Background(), "overflow", service.coordinator, load); err == nil || PublicError(err).Code != "BUSY" {
		t.Fatal("shared reader limit bypassed", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for range statisticsMaxLoads {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal("shared read survived shutdown", err)
		}
	}
}
