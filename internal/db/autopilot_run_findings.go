package db

import (
	"context"
	"ffuuzz/internal/autopilot/contract"
	"github.com/lib/pq"
)

var _ contract.RunFindingReader = (*CampaignStore)(nil)

func (s *CampaignStore) RunFindingRefs(ctx context.Context, campaignID, runID string, limit, offset int) (refs []string, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if err := s.checkRunFindingPage(ctx, campaignID, runID, limit, offset); err != nil {
		return nil, err
	}
	refs = []string{}
	err := s.db.SelectContext(ctx, &refs, `SELECT o.finding_id FROM finding_occurrences o JOIN findings f ON f.id=o.finding_id
 WHERE o.campaign_id=$1 AND o.run_id=$2 AND f.campaign_id=$1 ORDER BY o.finding_id LIMIT $3 OFFSET $4`, campaignID, runID, limit, offset)
	return refs, err
}

// Share admission only: live findings and historical report membership keep
// separate SQL so deleting a finding cannot erase it from a run's report.
func (s *CampaignStore) checkRunFindingPage(ctx context.Context, campaignID, runID string, limit, offset int) error {
	if !autopilotID(campaignID) || !autopilotID(runID) || limit < 1 || limit > 65 || offset < 0 || offset > 1_000_000 {
		return contract.ErrInvalid
	}
	var exists bool
	if err := s.db.GetContext(ctx, &exists, `SELECT EXISTS(SELECT 1 FROM campaign_runs WHERE campaign_id=$1 AND id=$2)`, campaignID, runID); err != nil {
		return err
	}
	if !exists {
		return contract.ErrNotFound
	}
	return nil
}

// Validate arbitrary bounded result references without limiting them to the
// first page or substituting the finding's original discovery run.
func (s *CampaignStore) VerifyRunFindingRefs(ctx context.Context, campaignID, runID string, refs []string) (storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(campaignID) || !autopilotID(runID) || len(refs) > 64 {
		return contract.ErrInvalid
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !autopilotID(ref) || seen[ref] {
			return contract.ErrInvalid
		}
		seen[ref] = true
	}
	if len(refs) == 0 {
		return nil
	}
	var count int
	err := s.db.GetContext(ctx, &count, `SELECT COUNT(*) FROM finding_occurrences o JOIN findings f ON f.id=o.finding_id
 JOIN campaign_runs r ON r.id=o.run_id AND r.campaign_id=o.campaign_id
 WHERE o.campaign_id=$1 AND o.run_id=$2 AND f.campaign_id=$1 AND o.finding_id=ANY($3::uuid[])`, campaignID, runID, pq.Array(refs))
	if err != nil {
		return err
	}
	if count != len(refs) {
		return contract.ErrPermission
	}
	return nil
}
