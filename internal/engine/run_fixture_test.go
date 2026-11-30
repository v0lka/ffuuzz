package engine

import (
	"context"
	"ffuuzz/internal/model"
	"fmt"
)

// Legacy fixtures delegate to status hooks; production requires the durable RunStore.
func (m *mockCampaignStore) BeginRun(ctx context.Context, c *model.Campaign, run model.CampaignRun) error {
	ok, err := m.UpdateStatus(ctx, c.ID, c.Status, model.CampaignStarting)
	if ok {
		m.runs.Store(run.ID, c.ID)
	}
	if err == nil && !ok {
		return fmt.Errorf("unexpected campaign state")
	}
	return err
}
func (m *mockCampaignStore) PrepareRun(context.Context, string, string) error { return nil }
func (m *mockCampaignStore) CompleteRun(ctx context.Context, id string, status model.CampaignStatus, _ model.ExecutionStats, _ string) error {
	campaign, ok := m.runs.Load(id)
	if !ok {
		return nil
	}
	_, err := m.UpdateStatus(ctx, campaign.(string), model.CampaignRunning, status)
	return err
}
func (m *mockCampaignStore) UpdateRunExecutionStats(context.Context, string, model.ExecutionStats) error {
	return nil
}
func (m *mockCampaignStore) UpdateExecutionStats(context.Context, string, model.ExecutionStats) error {
	return nil
}
func (m *mockCampaignStore) UpdateTrafficStats(context.Context, string, model.ExecutionStats) error {
	return nil
}
func (m *mockFindingStore) ObserveRunFinding(context.Context, string, string, string) error {
	return nil
}
func (m *mockReproduceFindingStore) ObserveRunFinding(context.Context, string, string, string) error {
	return nil
}
func (s *executionCampaignStore) UpdateTrafficStats(ctx context.Context, id string, stats model.ExecutionStats) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trafficSnapshot = stats
	return nil
}
func (s registryStore) UpdateTrafficStats(ctx context.Context, id string, stats model.ExecutionStats) error {
	return s.UpdateExecutionStats(ctx, id, stats)
}

func (s *resourceCampaignStore) BeginRun(ctx context.Context, c *model.Campaign, run model.CampaignRun) error {
	ok, err := s.UpdateStatus(ctx, c.ID, c.Status, model.CampaignStarting)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("unexpected campaign state")
	}
	s.mu.Lock()
	v := s.items[c.ID]
	v.ActiveRunID = run.ID
	s.items[c.ID] = v
	s.mu.Unlock()
	return nil
}
func (s *resourceCampaignStore) CompleteRun(ctx context.Context, id string, status model.CampaignStatus, _ model.ExecutionStats, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, c := range s.items {
		if c.ActiveRunID == id {
			c.Status = status
			s.items[k] = c
			return nil
		}
	}
	return fmt.Errorf("unknown run")
}

func (s uncertainStartupStore) BeginRun(ctx context.Context, c *model.Campaign, run model.CampaignRun) error {
	err := s.resourceCampaignStore.BeginRun(ctx, c, run)
	if err != nil {
		return err
	}
	s.cancel()
	return ctx.Err()
}
func (s *executionCampaignStore) UpdateRunExecutionStats(ctx context.Context, id string, stats model.ExecutionStats) error {
	return s.UpdateExecutionStats(ctx, id, stats)
}
func (s *executionCampaignStore) CompleteRun(ctx context.Context, id string, status model.CampaignStatus, stats model.ExecutionStats, reason string) error {
	if err := s.UpdateExecutionStats(ctx, id, stats); err != nil {
		return err
	}
	return s.mockCampaignStore.CompleteRun(ctx, id, status, stats, reason)
}
