package operations

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/model"
)

// History queries expose measurements and identities, never the private configuration snapshot.
type CampaignRunReader interface {
	FindingOccurrences(context.Context, string, int, int) ([]model.FindingOccurrence, error)
	ListRuns(context.Context, string, int, int) ([]model.CampaignRun, error)
	GetRun(context.Context, string, string) (*model.CampaignRun, error)
}

func (s *CampaignService) CampaignRuns(ctx context.Context, campaign string, limit, offset int) ([]model.CampaignRun, error) {
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if _, err = s.Campaign(ctx, campaign); err != nil {
		return nil, err
	}
	limit, err = normalizePage(limit, offset)
	if err != nil {
		return nil, err
	}
	if s.cfg.Runs == nil {
		return nil, Fail("UNAVAILABLE", "campaign history unavailable", KindUnavailable)
	}
	runs, err := s.cfg.Runs.ListRuns(ctx, campaign, limit, offset)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		safe, err := publicRun(runs[i])
		if err != nil {
			return nil, err
		}
		runs[i] = *safe
	}
	data, err := json.Marshal(runs)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxOutputBytes {
		return nil, Fail("OUTPUT_TOO_LARGE", "reduce the run history page size", KindTooLarge)
	}
	if runs == nil {
		runs = []model.CampaignRun{}
	}
	return runs, nil
}
func (s *CampaignService) CampaignRun(ctx context.Context, campaign, id string) (*model.CampaignRun, error) {
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	id, err = NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Runs == nil {
		return nil, Fail("UNAVAILABLE", "campaign history unavailable", KindUnavailable)
	}
	run, err := s.cfg.Runs.GetRun(ctx, campaign, id)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, Fail("NOT_FOUND", "campaign run not found", KindNotFound)
	}
	return publicRun(*run)
}
func publicRun(run model.CampaignRun) (*model.CampaignRun, error) {
	// History carries complete aggregate counters; live graph/scope payloads have separate queries.
	run.Execution.Visualization = nil
	run.Execution.Trends = nil
	run.Execution.ML = nil
	data, err := SanitizeJSON(run)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxOutputBytes {
		return nil, Fail("OUTPUT_TOO_LARGE", "campaign run exceeds output budget", KindTooLarge)
	}
	var safe model.CampaignRun
	if err := json.Unmarshal(data, &safe); err != nil {
		return nil, err
	}
	return &safe, nil
}

// History remains bounded and available independently of artifact retention.
func (s *FindingService) FindingOccurrences(ctx context.Context, id string, limit, offset int) ([]model.FindingOccurrence, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err = s.Finding(ctx, id); err != nil {
		return nil, err
	}
	limit, err = normalizePage(limit, offset)
	if err != nil {
		return nil, err
	}
	if s.cfg.Runs == nil {
		return nil, Fail("UNAVAILABLE", "finding history unavailable", KindUnavailable)
	}
	return s.cfg.Runs.FindingOccurrences(ctx, id, limit, offset)
}
