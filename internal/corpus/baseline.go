package corpus

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"ffuuzz/internal/model"
)

type BaselineStore interface {
	Save(context.Context, model.BaselineSnapshot) (bool, error)
	Get(context.Context, string, string) (*model.BaselineSnapshot, error)
	List(context.Context, string, int, int) ([]model.BaselineSnapshot, error)
}

type baselineCacheEntry struct {
	key       string
	snapshot  model.BaselineSnapshot
	expiresAt time.Time
}

// BaselineRepository caches persisted metadata only. Fresh replay controls are
// deliberately outside this repository and must still be collected per probe.
type BaselineRepository struct {
	store    BaselineStore
	capacity int
	now      func() time.Time
	locks    [32]sync.Mutex
	mu       sync.Mutex
	entries  map[string]*list.Element
	lru      *list.List
}

func NewBaselineRepository(store BaselineStore, capacity int) *BaselineRepository {
	if capacity <= 0 {
		capacity = 256
	}
	if capacity > 1024 {
		capacity = 1024
	}
	return &BaselineRepository{store: store, capacity: capacity, now: time.Now, entries: map[string]*list.Element{}, lru: list.New()}
}

func (r *BaselineRepository) keyLock(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &r.locks[h.Sum32()%uint32(len(r.locks))]
}

func cloneSnapshot(snapshot model.BaselineSnapshot) (model.BaselineSnapshot, error) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return model.BaselineSnapshot{}, err
	}
	if len(data) > 64<<10 {
		return model.BaselineSnapshot{}, fmt.Errorf("baseline metadata limit")
	}
	var copy model.BaselineSnapshot
	err = json.Unmarshal(data, &copy)
	return copy, err
}

func (r *BaselineRepository) cache(key string, snapshot model.BaselineSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old := r.entries[key]; old != nil {
		r.lru.Remove(old)
		delete(r.entries, key)
	}
	now := r.now()
	if !snapshot.Current(now) {
		return
	}
	expiresAt := now.Add(30 * time.Second)
	if snapshot.ExpiresAt.Before(expiresAt) {
		expiresAt = snapshot.ExpiresAt
	}
	r.entries[key] = r.lru.PushFront(baselineCacheEntry{key, snapshot, expiresAt})
	for r.lru.Len() > r.capacity {
		old := r.lru.Back()
		delete(r.entries, old.Value.(baselineCacheEntry).key)
		r.lru.Remove(old)
	}
}

func (r *BaselineRepository) Save(ctx context.Context, snapshot model.BaselineSnapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	copy, err := cloneSnapshot(snapshot)
	if err != nil {
		return err
	}
	key := snapshot.CampaignID + ":" + snapshot.RequestKey
	lock := r.keyLock(key)
	lock.Lock()
	defer lock.Unlock()
	accepted, err := r.store.Save(ctx, copy)
	if err != nil {
		return err
	}
	if accepted {
		r.cache(key, copy)
	} else {
		r.mu.Lock()
		if old := r.entries[key]; old != nil {
			r.lru.Remove(old)
			delete(r.entries, key)
		}
		r.mu.Unlock()
	}
	return nil
}

func (r *BaselineRepository) Get(ctx context.Context, campaignID, requestKey string) (*model.BaselineSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if campaignID == "" || !model.BaselineHashValid(requestKey) {
		return nil, fmt.Errorf("invalid baseline identity")
	}
	key := campaignID + ":" + requestKey
	lock := r.keyLock(key)
	lock.Lock()
	defer lock.Unlock()
	r.mu.Lock()
	if element := r.entries[key]; element != nil {
		entry := element.Value.(baselineCacheEntry)
		if r.now().Before(entry.expiresAt) && entry.snapshot.Current(r.now()) {
			r.lru.MoveToFront(element)
			r.mu.Unlock()
			copy, err := cloneSnapshot(entry.snapshot)
			return &copy, err
		}
		r.lru.Remove(element)
		delete(r.entries, key)
	}
	r.mu.Unlock()
	snapshot, err := r.store.Get(ctx, campaignID, requestKey)
	if err != nil || snapshot == nil {
		return snapshot, err
	}
	if err := snapshot.Validate(); err != nil {
		return nil, err
	}
	if snapshot.CampaignID != campaignID || snapshot.RequestKey != requestKey {
		return nil, fmt.Errorf("baseline identity mismatch")
	}
	copy, err := cloneSnapshot(*snapshot)
	if err != nil {
		return nil, err
	}
	r.cache(key, copy)
	return snapshot, nil
}

func (r *BaselineRepository) List(ctx context.Context, campaignID string, limit, offset int) ([]model.BaselineSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if campaignID == "" || limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, fmt.Errorf("invalid baseline pagination")
	}
	return r.store.List(ctx, campaignID, limit, offset)
}
