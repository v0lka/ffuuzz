package engine

import (
	"context"
	"ffuuzz/internal/model"
)

// Every production run reserves and completes durable history; no optional fallback.
type RunStore interface {
	BeginRun(context.Context, *model.Campaign, model.CampaignRun) error
	PrepareRun(context.Context, string, string) error
	CompleteRun(context.Context, string, model.CampaignStatus, model.ExecutionStats, string) error
	UpdateRunExecutionStats(context.Context, string, model.ExecutionStats) error
}

type runStatistics struct {
	store RunStore
	id    string
}

func (s runStatistics) UpdateExecutionStats(ctx context.Context, _ string, v model.ExecutionStats) error {
	return s.store.UpdateRunExecutionStats(ctx, s.id, v)
}

type trafficStatistics struct {
	store interface {
		UpdateTrafficStats(context.Context, string, model.ExecutionStats) error
	}
}

func (s trafficStatistics) UpdateExecutionStats(ctx context.Context, id string, v model.ExecutionStats) error {
	return s.store.UpdateTrafficStats(ctx, id, v)
}
