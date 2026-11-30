package corpus

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"ffuuzz/internal/model"
)

// Source keeps planning metadata separate from immutable session payloads.
// Borrowed sessions are read-only; release after the complete task, including
// controls/triage. Implementations must preserve recording and exchange order.
type Source interface {
	Digest() string
	Index() []model.RecordingSession
	Borrow(context.Context, int) (model.RecordingSession, func(), error)
	Stats() model.CorpusStats
	Close() error
}

const (
	maxCachedSessions = 128
	maxSnapshotLoads  = 4
)

var ErrSnapshotClosed = errors.New("corpus snapshot closed")
var ErrSnapshotCorrupt = errors.New("corpus snapshot integrity check failed")

type snapshotSlot struct {
	offset int64
	size   int
	digest [32]byte
}
type cachedSession struct {
	index, pins int
	session     model.RecordingSession
	order       *list.Element
}

// Storage owns an anonymous file; positional reads may run concurrently.
type snapshotStorage interface {
	io.ReaderAt
	io.Writer
	io.Closer
}

// Snapshot stores complete sessions in a private, anonymous temporary file.
// Its descriptor owns the file lifetime, including process crashes. Only a
// compact body/header-free index and a leased LRU working set stay resident.
type Snapshot struct {
	mu           sync.Mutex
	file         snapshotStorage
	index        []model.RecordingSession
	slots        []snapshotSlot
	limits       model.StorageLimits
	exchanges    int
	sealed       bool
	stats        model.CorpusStats
	cache        map[int]*cachedSession
	order        *list.List
	changed      chan struct{}
	waiters      int
	loading      map[int]bool
	loadingBytes int64
}

func NewSnapshot(limits model.StorageLimits) (*Snapshot, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	f, err := newSnapshotFile()
	if err != nil {
		return nil, errors.New("create corpus snapshot failed")
	}
	return &Snapshot{file: f, limits: limits, cache: make(map[int]*cachedSession), loading: make(map[int]bool), order: list.New(), changed: make(chan struct{}), stats: model.CorpusStats{Available: true, CacheLimitBytes: min(limits.CorpusCacheBytes, limits.CorpusBytes)}}, nil
}

// Append is startup-only. The serialized-byte quota also covers recording
// metadata/empty sessions, which exchange-only SQL preflight cannot account for.
func (s *Snapshot) Append(ctx context.Context, session model.RecordingSession) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stats.Closed {
		return ErrSnapshotClosed
	}
	if s.sealed {
		return errors.New("corpus snapshot already sealed")
	}
	if len(session.Entries) > s.limits.CorpusExchanges-s.exchanges {
		return model.ErrStorageLimit
	}
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	if int64(len(data)) > s.limits.CorpusBytes-s.stats.SnapshotBytes {
		return model.ErrStorageLimit
	}
	n, err := s.file.Write(data)
	if err != nil || n != len(data) {
		return errors.New("write corpus snapshot failed")
	}
	s.slots = append(s.slots, snapshotSlot{s.stats.SnapshotBytes, len(data), sha256.Sum256(data)})
	// Keep exactly the fields used by planner and legacy recorded baselines.
	meta := session
	meta.Entries = make([]model.Exchange, len(session.Entries))
	for i, ex := range session.Entries {
		meta.Entries[i] = model.Exchange{RequestID: ex.RequestID, DurationMs: ex.DurationMs, Request: model.RequestData{Method: ex.Request.Method, Path: ex.Request.Path}, Response: model.ResponseData{Status: ex.Response.Status}}
	}
	s.index = append(s.index, meta)
	s.exchanges += len(session.Entries)
	s.stats.Exchanges = s.exchanges
	s.stats.Sessions++
	s.stats.SnapshotBytes += int64(len(data))
	return nil
}

func (s *Snapshot) Seal() { s.mu.Lock(); s.sealed = true; s.mu.Unlock() }

// Index is immutable after Seal and remains valid until the campaign finishes.
func (s *Snapshot) Index() []model.RecordingSession { return s.index }

// Hot leases allocate no wakeup channel when nobody is waiting for capacity or a load.
func (s *Snapshot) notifyLocked() {
	if s.waiters > 0 {
		close(s.changed)
		s.changed = make(chan struct{})
	}
}

func (s *Snapshot) evictLocked(entry *cachedSession) {
	delete(s.cache, entry.index)
	s.order.Remove(entry.order)
	s.stats.CachedBytes -= int64(s.slots[entry.index].size)
	s.stats.CachedSessions--
}

// makeRoomLocked evicts only unborrowed sessions. One session larger than the
// byte budget is allowed alone; its immutable payload can be shared by callers.
func (s *Snapshot) makeRoomLocked(size int64) bool {
	for e := s.order.Back(); e != nil && (s.stats.CachedBytes+s.loadingBytes+size > s.stats.CacheLimitBytes || len(s.cache)+len(s.loading) >= maxCachedSessions); {
		previous := e.Prev()
		entry := s.cache[e.Value.(int)]
		if entry.pins == 0 {
			s.evictLocked(entry)
		}
		e = previous
	}
	return len(s.cache)+len(s.loading) < maxCachedSessions && (s.stats.CachedBytes+s.loadingBytes+size <= s.stats.CacheLimitBytes || len(s.cache)+len(s.loading) == 0)
}

func (s *Snapshot) release(entry *cachedSession) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			entry.pins--
			if !s.stats.Closed && entry.pins == 0 && int64(s.slots[entry.index].size) > s.stats.CacheLimitBytes {
				s.evictLocked(entry)
			}
			s.notifyLocked()
		})
	}
}

func (s *Snapshot) Borrow(ctx context.Context, index int) (model.RecordingSession, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return model.RecordingSession{}, nil, err
		}
		s.mu.Lock()
		if s.stats.Closed {
			s.mu.Unlock()
			return model.RecordingSession{}, nil, ErrSnapshotClosed
		}
		if !s.sealed || index < 0 || index >= len(s.slots) {
			s.mu.Unlock()
			return model.RecordingSession{}, nil, errors.New("invalid corpus snapshot index")
		}
		if entry := s.cache[index]; entry != nil {
			entry.pins++
			s.order.MoveToFront(entry.order)
			s.stats.CacheHits++
			s.mu.Unlock()
			return entry.session, s.release(entry), nil
		}
		slot := s.slots[index]
		// Reserve both bytes and a slot before releasing the lock. Identical
		// misses share one load; distinct loads cannot overcommit the cache.
		if s.loading[index] || len(s.loading) >= maxSnapshotLoads || !s.makeRoomLocked(int64(slot.size)) {
			changed := s.changed
			s.waiters++
			s.stats.Waits++
			s.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			s.mu.Lock()
			s.waiters--
			s.mu.Unlock()
			continue
		}
		s.loading[index] = true
		s.loadingBytes += int64(slot.size)
		reader := s.file
		s.mu.Unlock()

		// Disk reads, hashing and decoding leave the metadata lock free.
		session, err := readSnapshotSession(ctx, reader, slot)
		s.mu.Lock()
		delete(s.loading, index)
		s.loadingBytes -= int64(slot.size)
		if s.stats.Closed {
			err = ErrSnapshotClosed
		} else if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			s.notifyLocked()
			s.mu.Unlock()
			return model.RecordingSession{}, nil, err
		}
		entry := &cachedSession{index: index, pins: 1, session: session, order: s.order.PushFront(index)}
		s.cache[index] = entry
		s.stats.Loads++
		s.stats.CachedBytes += int64(slot.size)
		s.stats.CachedSessions++
		s.stats.PeakCachedBytes = max(s.stats.PeakCachedBytes, s.stats.CachedBytes)
		s.notifyLocked()
		s.mu.Unlock()
		return session, s.release(entry), nil
	}
}

// Verify the sealed bytes before decoding; canceled work avoids an unnecessary JSON pass.
func readSnapshotSession(ctx context.Context, reader io.ReaderAt, slot snapshotSlot) (model.RecordingSession, error) {
	data := make([]byte, slot.size)
	n, err := reader.ReadAt(data, slot.offset)
	if err != nil || n != len(data) {
		return model.RecordingSession{}, ErrSnapshotCorrupt
	}
	if err := ctx.Err(); err != nil {
		return model.RecordingSession{}, err
	}
	if sha256.Sum256(data) != slot.digest {
		return model.RecordingSession{}, ErrSnapshotCorrupt
	}
	var session model.RecordingSession
	if err := json.Unmarshal(data, &session); err != nil {
		return model.RecordingSession{}, ErrSnapshotCorrupt
	}
	return session, nil
}

func (s *Snapshot) Stats() model.CorpusStats { s.mu.Lock(); defer s.mu.Unlock(); return s.stats }

func (s *Snapshot) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stats.Closed {
		return nil
	}
	s.stats.Closed = true
	s.cache = nil
	s.order.Init()
	s.stats.CachedBytes = 0
	s.stats.CachedSessions = 0
	s.notifyLocked()
	return s.file.Close()
}

// MemorySource preserves the lightweight in-process engine/test interface.
// Production campaigns use a streamed Snapshot even with a legacy reader.
type MemorySource struct{ Sessions []model.RecordingSession }

func (s MemorySource) Index() []model.RecordingSession { return s.Sessions }
func (s MemorySource) Borrow(ctx context.Context, index int) (model.RecordingSession, func(), error) {
	if err := ctx.Err(); err != nil {
		return model.RecordingSession{}, nil, err
	}
	if index < 0 || index >= len(s.Sessions) {
		return model.RecordingSession{}, nil, errors.New("invalid corpus index")
	}
	return s.Sessions[index], func() {}, nil
}
func (s MemorySource) Stats() model.CorpusStats {
	stats := model.CorpusStats{Sessions: len(s.Sessions)}
	for _, session := range s.Sessions {
		stats.Exchanges += len(session.Entries)
	}
	return stats
}
func (MemorySource) Close() error { return nil }

// Hash ordered session digests; sealed slots already cover every serialized input byte.
func (s *Snapshot) Digest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := sha256.New()
	for _, slot := range s.slots {
		_, _ = h.Write(slot.digest[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}
func (m MemorySource) Digest() string {
	h := sha256.New()
	for _, session := range m.Sessions {
		data, _ := json.Marshal(session)
		sum := sha256.Sum256(data)
		_, _ = h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}
