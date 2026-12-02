package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

// CampaignLookupStore supplies the persisted rate and counters for a manual
// reproduction after the campaign itself has finished.
type CampaignLookupStore interface {
	GetByID(context.Context, string) (*model.Campaign, error)
}

type campaignTraffic struct {
	tracker *executionTracker
	policy  *replayer.TrafficPolicy
	limiter *Limiter
	finish  func() error
	flush   func() error
	users   int
	retire  uint64
	cleanup *time.Timer
	rate    *adaptiveRate
	idleAt  time.Time
	pending chan struct{} // one initialization or final flush for this campaign
}

const maxIdleCampaignTraffic = 128

type campaignTrafficRegistry struct {
	mu       sync.Mutex
	entries  map[string]*campaignTraffic
	store    CampaignStore
	logger   zerolog.Logger
	global   *Limiter
	acquire  func(context.Context) (func(), error)
	adaptive bool
}

func newCampaignTrafficRegistry(store CampaignStore, logger zerolog.Logger) *campaignTrafficRegistry {
	return &campaignTrafficRegistry{entries: make(map[string]*campaignTraffic), store: store, logger: logger}
}

func (r *campaignTrafficRegistry) createLocked(id string, rps int, initial model.ExecutionStats) *campaignTraffic {
	t := &campaignTraffic{tracker: &executionTracker{stats: initial}, limiter: NewLimiter(rps, r.global), users: 1}
	t.policy = &replayer.TrafficPolicy{Wait: t.limiter.Acquire, Observe: t.tracker.request}
	if r.acquire != nil {
		t.policy.Wait = nil
		t.policy.Acquire = func(ctx context.Context) (func(), error) {
			return r.acquire(traffic.WithPacing(ctx, t.limiter, 0))
		}
	}
	if r.adaptive && r.global != nil {
		ceiling := r.global.Rate()
		if rps > 0 {
			ceiling = min(ceiling, float64(rps))
		}
		t.rate = newAdaptiveRate(t.limiter, ceiling, initial.AdaptiveRate)
		t.policy.Completed = t.rate.observeResult
		t.policy.ControlCompleted = t.rate.observeControl
		t.tracker.rateSnapshot = t.rate.snapshot
	} else {
		t.tracker.stats.AdaptiveRate = model.AdaptiveRateStats{}
	}
	// Share existing restored controls with statistical monitoring, independently of pacing.
	var previous model.ControlTrends
	if initial.Trends != nil {
		previous = *initial.Trends
	}
	trends := anomaly.NewControlTrendTracker(previous)
	t.policy.ControlObserved = trends.Observe
	t.tracker.trendSnapshot = trends.Snapshot
	store := trafficStatistics{store: r.store}
	t.finish, t.flush = persistExecutionStatsWithFlush(store, id, t.tracker, r.logger)
	r.entries[id] = t
	return t
}

func (r *campaignTrafficRegistry) release(id string) func() error {
	var once sync.Once
	var err error
	return func() error {
		once.Do(func() {
			r.mu.Lock()
			t := r.entries[id]
			t.users--
			if t.users != 0 {
				flush := t.flush
				r.mu.Unlock()
				err = flush()
				return
			}
			// Same-campaign readers wait for the flush; other campaigns stay independent.
			done := make(chan struct{})
			t.pending = done
			r.mu.Unlock()
			err = t.finish()

			r.mu.Lock()
			defer r.mu.Unlock()
			t.idleAt = time.Now()
			retention := t.limiter.IdleRetention()
			if t.rate != nil {
				retention = max(retention, t.rate.idleRetention())
			}
			t.retire++
			generation := t.retire
			t.cleanup = time.AfterFunc(retention, func() {
				r.mu.Lock()
				defer r.mu.Unlock()
				if r.entries[id] == t && t.users == 0 && t.pending == nil && t.retire == generation {
					t.limiter.Close()
					delete(r.entries, id)
				}
			})
			t.pending = nil
			close(done)
			r.trimIdleLocked()
		})
		return err
	}
}

// Bound retained per-campaign timing maps even when many short campaigns finish.
// Their final scheduling snapshot was already flushed before retirement; a
// later reproduction restores its bounded pause/rate from the campaign store.
func (r *campaignTrafficRegistry) trimIdleLocked() {
	for {
		idle := 0
		var oldestID string
		var oldest *campaignTraffic
		for id, entry := range r.entries {
			if entry.users != 0 || entry.pending != nil {
				continue
			}
			idle++
			if oldest == nil || entry.idleAt.Before(oldest.idleAt) {
				oldestID, oldest = id, entry
			}
		}
		if idle <= maxIdleCampaignTraffic {
			return
		}
		if oldest.cleanup != nil {
			oldest.cleanup.Stop()
		}
		oldest.limiter.Close()
		delete(r.entries, oldestID)
	}
}

func (r *campaignTrafficRegistry) forCampaign(id string, rps int) (*campaignTraffic, func() error) {
	for {
		r.mu.Lock()
		t := r.entries[id]
		if t != nil && t.pending != nil {
			done := t.pending
			r.mu.Unlock()
			<-done
			continue
		}
		if t != nil {
			// Reused pacing keeps its history while applying this run's configured cap.
			if t.rate != nil {
				ceiling := r.global.Rate()
				if rps > 0 {
					ceiling = min(ceiling, float64(rps))
				}
				t.rate.setCeiling(ceiling)
			} else {
				t.limiter.SetRate(float64(rps), time.Time{})
			}
			r.reuseLocked(id, t)
		} else {
			t = r.createLocked(id, rps, model.ExecutionStats{Available: true})
		}
		r.mu.Unlock()
		return t, r.release(id)
	}
}

func (r *campaignTrafficRegistry) forReproduce(ctx context.Context, id string) (*replayer.TrafficPolicy, func() error, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		r.mu.Lock()
		if t := r.entries[id]; t != nil {
			if t.pending != nil {
				done := t.pending
				r.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
			}
			r.reuseLocked(id, t)
			r.mu.Unlock()
			return t.policy, r.release(id), nil
		}
		store, ok := r.store.(CampaignLookupStore)
		if !ok {
			r.mu.Unlock()
			return nil, nil, fmt.Errorf("campaign lookup is unavailable")
		}
		// A placeholder coalesces this identity's first read without holding a SQL lock.
		pending := &campaignTraffic{pending: make(chan struct{})}
		r.entries[id] = pending
		r.mu.Unlock()

		lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		campaign, err := store.GetByID(lookupCtx, id)
		cancel()
		if err == nil {
			err = ctx.Err()
		}
		if err == nil && campaign == nil {
			err = fmt.Errorf("campaign %s not found", id)
		}
		r.mu.Lock()
		if err != nil {
			delete(r.entries, id)
			close(pending.pending)
			r.mu.Unlock()
			return nil, nil, fmt.Errorf("load campaign replay limits: %w", err)
		}
		t := r.createLocked(id, campaign.Config.Limits.RPS, campaign.Traffic)
		close(pending.pending)
		r.mu.Unlock()
		return t.policy, r.release(id), nil
	}
}

func (r *campaignTrafficRegistry) reuseLocked(id string, t *campaignTraffic) {
	if t.users == 0 {
		t.retire++
		if t.cleanup != nil {
			t.cleanup.Stop()
		}
		store := trafficStatistics{store: r.store}
		t.finish, t.flush = persistExecutionStatsWithFlush(store, id, t.tracker, r.logger)
	}
	t.users++
}
