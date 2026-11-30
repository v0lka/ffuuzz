package engine

import (
	"context"
	"fmt"
	"time"

	"ffuuzz/internal/model"
)

// A runtime entry remains owned until its terminal state is acknowledged.
type campaignRuntime struct {
	run       *model.CampaignRun
	execution *executionTracker
	cancel    context.CancelCauseFunc
	release   func()
	reason    string
	pending   bool // protected by Engine.mu
}

func (e *Engine) releaseCampaignLocked(id string, active *campaignRuntime) {
	if e.running[id] == active && !active.pending {
		delete(e.running, id)
	}
}

func (e *Engine) completeCampaign(ctx context.Context, id string, active *campaignRuntime, status model.CampaignStatus, from ...model.CampaignStatus) error {
	e.mu.Lock()
	active.pending = true
	e.mu.Unlock()
	// The receipt gate serializes retries; capture the final outcome only once.
	var outcome *model.ExecutionStats
	return e.completions.TryOwned(ctx, "campaign:"+id, func(write context.Context) error {
		// Late metadata must still attach to this run, including its counters and occurrence.
		if e.completions.hasCampaignDrafts(id) {
			return fmt.Errorf("finding metadata acknowledgement pending")
		}
		// Late findings contribute before capture; live pacing never changes a retry.
		if outcome == nil {
			stats := model.ExecutionStats{}
			if active.execution != nil {
				active.execution.freezeVisualization(time.Now())
				stats = active.execution.snapshot()
			}
			outcome = &stats
		}
		if active.run != nil {
			return e.campaigns.CompleteRun(write, active.run.ID, status, *outcome, active.reason)
		}
		ok, err := e.transitionCampaign(write, id, status, from...)
		if err != nil {
			return err
		}
		if !ok {
			// A committed write may lose its acknowledgement; verify before retrying.
			if reader, exists := e.campaigns.(CampaignLookupStore); exists {
				c, readErr := reader.GetByID(write, id)
				if readErr == nil && c != nil && c.Status == status {
					return nil
				}
			}
			return fmt.Errorf("terminal campaign transition not acknowledged")
		}
		return nil
	}, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		active.pending = false
		if active.release != nil {
			active.release()
		}
		if e.running[id] == active {
			delete(e.running, id)
		}
	})
}

func (r *campaignRuntime) runID() string {
	if r.run == nil {
		return ""
	}
	return r.run.ID
}

// Pending receipts retain admission, bounding memory while storage is unavailable.
func (e *Engine) releaseReservation(active *campaignRuntime) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !active.pending && active.release != nil {
		active.release()
	}
}
