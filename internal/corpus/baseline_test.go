package corpus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type memoryBaselineStore struct {
	mu      sync.Mutex
	data    map[string]model.BaselineSnapshot
	reads   int
	writes  int
	saveErr error
}

func (s *memoryBaselineStore) Save(ctx context.Context, snapshot model.BaselineSnapshot) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.saveErr != nil {
		return false, s.saveErr
	}
	s.writes++
	if s.data == nil {
		s.data = map[string]model.BaselineSnapshot{}
	}
	key := snapshot.CampaignID + ":" + snapshot.RequestKey
	if old, exists := s.data[key]; exists && old.MeasuredAt.After(snapshot.MeasuredAt) {
		return false, nil
	}
	copy, err := cloneSnapshot(snapshot)
	if err != nil {
		return false, err
	}
	s.data[key] = copy
	return true, nil
}

func (s *memoryBaselineStore) Get(ctx context.Context, campaignID, key string) (*model.BaselineSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.reads++
	value, ok := s.data[campaignID+":"+key]
	if !ok {
		return nil, nil
	}
	copy, err := cloneSnapshot(value)
	return &copy, err
}

func (s *memoryBaselineStore) List(ctx context.Context, campaignID string, limit, offset int) ([]model.BaselineSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var result []model.BaselineSnapshot
	for _, value := range s.data {
		if value.CampaignID == campaignID {
			result = append(result, value)
		}
	}
	return result, nil
}

func cacheSnapshot(now time.Time) model.BaselineSnapshot {
	metric := &model.BaselineMetric{Min: 10, Max: 30, P50: 20, Mean: 20, StdDev: 8}
	return model.BaselineSnapshot{SchemaVersion: 1, Source: "live_control", CampaignID: "campaign", RequestKey: strings.Repeat("a", 64), TargetHash: strings.Repeat("b", 64), ContextHash: strings.Repeat("c", 64), PrefixLength: 1, Quality: "ready", MeasuredAt: now, ExpiresAt: now.Add(time.Minute), SampleCount: 3, StatusCodes: []int{200}, Headers: map[string][]string{"Content-Type": {"application/json"}}, JSONShapes: []map[string]string{{"/value": "number"}}, LatencyMs: metric, ResponseSize: metric}
}

func TestBaselineRepositoryRestartsIsolationExpiryAndCopies(t *testing.T) {
	now := time.Now().UTC()
	store := &memoryBaselineStore{}
	first := NewBaselineRepository(store, 2)
	first.now = func() time.Time { return now }
	snapshot := cacheSnapshot(now)
	if err := first.Save(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Headers["Content-Type"][0] = "changed-by-caller"
	snapshot.JSONShapes[0]["/value"] = "changed"
	second := NewBaselineRepository(store, 2)
	second.now = func() time.Time { return now }
	read, err := second.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || read == nil || read.Headers["Content-Type"][0] != "application/json" {
		t.Fatal(read, err)
	}
	read.Headers["Content-Type"][0] = "changed-after-read"
	read.JSONShapes[0]["/value"] = "changed-after-read"
	read, err = second.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || store.reads != 1 || read.JSONShapes[0]["/value"] != "number" || read.Headers["Content-Type"][0] != "application/json" {
		t.Fatal("cache aliased callers or missed", read, err, store.reads)
	}
	other, err := second.Get(context.Background(), "other-campaign", snapshot.RequestKey)
	if err != nil || other != nil {
		t.Fatal("cross-campaign baseline", other, err)
	}
	now = now.Add(time.Minute)
	read, err = second.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || read == nil || read.Current(now) || store.reads != 3 {
		t.Fatal("expired baseline considered current", read, err, store.reads)
	}
}

func TestBaselineRepositoryCacheBoundAndExternalRefresh(t *testing.T) {
	now := time.Now().UTC()
	store := &memoryBaselineStore{}
	repository := NewBaselineRepository(store, 2)
	repository.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		snapshot := cacheSnapshot(now)
		snapshot.RequestKey = fmt.Sprintf("%064x", i)
		if err := repository.Save(context.Background(), snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if repository.lru.Len() != 2 || len(repository.entries) != 2 {
		t.Fatal("cache grew past limit")
	}
	key := fmt.Sprintf("%064x", 2)
	updated := cacheSnapshot(now.Add(time.Second))
	updated.RequestKey, updated.StatusCodes = key, []int{201}
	if _, err := store.Save(context.Background(), updated); err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	read, err := repository.Get(context.Background(), "campaign", key)
	if err != nil || read.StatusCodes[0] != 201 {
		t.Fatal("stale cache hid another process update", read, err)
	}
}

func TestBaselineRepositoryFailureInvalidationAndCancellation(t *testing.T) {
	now := time.Now().UTC()
	store := &memoryBaselineStore{saveErr: errors.New("db offline")}
	repository := NewBaselineRepository(store, 2)
	repository.now = func() time.Time { return now }
	snapshot := cacheSnapshot(now)
	if err := repository.Save(context.Background(), snapshot); !errors.Is(err, store.saveErr) || len(repository.entries) != 0 {
		t.Fatal("failed write became cached", err)
	}
	store.saveErr = nil
	if err := repository.Save(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	unavailable := cacheSnapshot(now.Add(time.Nanosecond))
	unavailable.Quality, unavailable.SampleCount, unavailable.Reasons = "unavailable", 0, []string{"live_controls_unavailable"}
	unavailable.LatencyMs, unavailable.ResponseSize, unavailable.StatusCodes = nil, nil, nil
	if err := repository.Save(context.Background(), unavailable); err != nil || len(repository.entries) != 0 {
		t.Fatal("failure kept old ready cache", err)
	}
	got, err := repository.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || got.Quality != "unavailable" || got.Current(now) {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := repository.Get(ctx, snapshot.CampaignID, snapshot.RequestKey); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := repository.Save(ctx, snapshot); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBaselineRepositoryConcurrentWritersKeepNewestObservation(t *testing.T) {
	now := time.Now().UTC()
	store := &memoryBaselineStore{}
	repository := NewBaselineRepository(store, 2)
	repository.now = func() time.Time { return now.Add(time.Second) }
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := repository.Save(context.Background(), cacheSnapshot(now.Add(time.Duration(i)))); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	got, err := repository.Get(context.Background(), "campaign", strings.Repeat("a", 64))
	if err != nil || !got.MeasuredAt.Equal(now.Add(39*time.Nanosecond)) {
		t.Fatal("older observation overwrote newest", got, err)
	}
}

// Quantiles and distribution slices must not alias saves, cache reads or restarts.
func TestBaselineStatisticsRepositoryOwnershipAndRestart(t *testing.T) {
	now := time.Now().UTC()
	snapshot := cacheSnapshot(now)
	p90, p99 := 30.0, 30.0
	snapshot.LatencyMs.P90, snapshot.LatencyMs.P99 = &p90, &p99
	snapshot.StatisticsVersion = model.BaselineStatisticsVersion
	snapshot.StatusDistribution = []model.BaselineStatusFrequency{{StatusCode: 200, Count: 3}}
	store := &memoryBaselineStore{}
	repository := NewBaselineRepository(store, 2)
	if err := repository.Save(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	*snapshot.LatencyMs.P90 = 999
	snapshot.StatusDistribution[0].Count = 999
	for _, reader := range []*BaselineRepository{repository, NewBaselineRepository(store, 2)} {
		read, err := reader.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
		if err != nil || read == nil || read.Validate() != nil || *read.LatencyMs.P90 != 30 || read.StatusDistribution[0].Count != 3 {
			t.Fatal(read, err)
		}
		*read.ResponseSize.P99 = 999
		read.StatusDistribution[0].Count = 999
		again, err := reader.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
		if err != nil || *again.ResponseSize.P99 != 30 || again.StatusDistribution[0].Count != 3 {
			t.Fatal("read changed cached statistics", again, err)
		}
	}
}
