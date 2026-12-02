package engine

import (
	"context"
	"fmt"
	"sync"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

type runtimeResources struct {
	mu        sync.Mutex
	limits    model.RuntimeLimits
	campaigns map[string]int
	workers   int
}

func newRuntimeResources(l model.RuntimeLimits) *runtimeResources {
	return &runtimeResources{limits: l, campaigns: make(map[string]int)}
}

// Invalid programmatic options retain bounded defaults. CLI configuration is
// validated before constructing the engine and reports invalid values to users.
func WithRuntimeLimits(l model.RuntimeLimits) EngineOption {
	return func(e *Engine) {
		if l.Validate() == nil {
			e.resources = newRuntimeResources(l)
		}
	}
}

func (r *runtimeResources) reserve(id string, workers int) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.campaigns[id]; exists {
		return nil, fmt.Errorf("%w: campaign already starting or running", model.ErrResourceLimit)
	}
	if len(r.campaigns) >= r.limits.MaxCampaigns || workers > r.limits.MaxWorkers-r.workers {
		return nil, fmt.Errorf("%w: concurrent campaign or worker budget exceeded", model.ErrResourceLimit)
	}
	r.campaigns[id] = workers
	r.workers += workers
	var once sync.Once
	return func() { once.Do(func() { r.mu.Lock(); r.workers -= workers; delete(r.campaigns, id); r.mu.Unlock() }) }, nil
}

// WithTrafficController connects HTTP campaigns to the application-wide budget.
func WithTrafficController(controller *traffic.Controller) EngineOption {
	return func(e *Engine) {
		if controller != nil {
			e.network = controller
		}
	}
}

// AcquireExternalTraffic preserves the engine API for existing integrations.
func (e *Engine) AcquireExternalTraffic(ctx context.Context) (func(), error) {
	return e.network.Acquire(ctx)
}
