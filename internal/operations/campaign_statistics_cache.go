package operations

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"ffuuzz/internal/operations/jobruntime"
)

const statisticsTTL = time.Second
const statisticsMaxEntries = 64
const statisticsMaxBytes = 8 << 20
const statisticsMaxLoads = 16

type statisticsEntry struct {
	data    []byte
	expires time.Time
}

type statisticsCall struct {
	done        chan struct{}
	data        []byte
	err         error
	invalidated bool
}

// Entries hold encoded statistics only; callers receive independent mutable views.
type campaignStatisticsCache struct {
	mu      sync.Mutex
	entries map[string]statisticsEntry
	calls   map[string]*statisticsCall
	bytes   int
}

// CampaignStatistics shares short-lived reads across REST and SSE observers.
// CampaignStatus remains a fresh read for command and MCP resource semantics.
func (s *CampaignService) CampaignStatistics(ctx context.Context, id string) (*model.CampaignStats, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	data, err := s.statistics.read(ctx, id, s.coordinator, func(shared context.Context) ([]byte, error) {
		value, err := s.CampaignStatus(shared, id)
		if err != nil {
			return nil, err
		}
		return json.Marshal(value.Stats)
	})
	if err != nil {
		return nil, err
	}
	var result model.CampaignStats
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *campaignStatisticsCache) read(ctx context.Context, id string, owner *coordinator, load func(context.Context) ([]byte, error)) ([]byte, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.entries == nil {
			c.entries = make(map[string]statisticsEntry)
			c.calls = make(map[string]*statisticsCall)
		}
		// Lazy expiry has no background timers and bounds retained payloads and keys.
		for key, entry := range c.entries {
			if !time.Now().Before(entry.expires) {
				c.bytes -= len(entry.data)
				delete(c.entries, key)
			}
		}
		if entry, ok := c.entries[id]; ok {
			c.mu.Unlock()
			return entry.data, nil
		}
		call := c.calls[id]
		if call == nil || call.invalidated {
			// The service owns the read: one canceled subscriber cannot cancel others.
			shared, finish, err := owner.Tasks.Begin(context.Background(), "campaign_statistics", statisticsMaxLoads, 2*time.Second)
			if err != nil {
				c.mu.Unlock()
				return nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), Fail("BUSY", "statistics reader limit reached", KindBusy))
			}
			call = &statisticsCall{done: make(chan struct{})}
			c.calls[id] = call
			go c.load(id, call, shared, finish, load, owner.onBackgroundError)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			// Invalidated readers join the current snapshot instead of publishing old state.
			c.mu.Lock()
			invalidated := call.invalidated
			c.mu.Unlock()
			if !invalidated {
				return call.data, call.err
			}
		}
	}
}

func (c *campaignStatisticsCache) load(id string, call *statisticsCall, ctx context.Context, finish func(), load func(context.Context) ([]byte, error), report func(error)) {
	defer finish()
	defer func() {
		if recover() != nil {
			contract.ReportPanic(report, "campaign statistics")
			call.err = Fail("INTERNAL", "statistics read failed", KindInternal)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.calls[id] == call {
			delete(c.calls, id)
		}
		if call.err == nil && !call.invalidated && len(call.data) <= statisticsMaxBytes {
			// Evict the soonest-expiring entry before admitting a new payload.
			for len(c.entries) >= statisticsMaxEntries || c.bytes+len(call.data) > statisticsMaxBytes {
				var oldest string
				var expiry time.Time
				for key, entry := range c.entries {
					if expiry.IsZero() || entry.expires.Before(expiry) {
						oldest, expiry = key, entry.expires
					}
				}
				c.bytes -= len(c.entries[oldest].data)
				delete(c.entries, oldest)
			}
			c.entries[id] = statisticsEntry{call.data, time.Now().Add(statisticsTTL)}
			c.bytes += len(call.data)
		}
		close(call.done)
	}()
	call.data, call.err = load(ctx)
	if call.err == nil {
		call.err = ctx.Err()
	}
}

func (c *campaignStatisticsCache) invalidate(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[id]; ok {
		c.bytes -= len(entry.data)
		delete(c.entries, id)
	}
	if call := c.calls[id]; call != nil {
		call.invalidated = true
	}
}
