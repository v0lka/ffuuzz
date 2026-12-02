package db

import "context"

// ReportRunFindingRefs retains every persisted run association, including one
// whose mutable finding row was deleted. Reporting can then expose unavailable
// evidence instead of interpreting a missing detail row as a clean execution.
func (s *CampaignStore) ReportRunFindingRefs(ctx context.Context, campaignID, runID string, limit, offset int) (refs []string, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if err := s.checkRunFindingPage(ctx, campaignID, runID, limit, offset); err != nil {
		return nil, err
	}
	refs = []string{}
	err := s.db.SelectContext(ctx, &refs, `SELECT finding_id FROM finding_occurrences
 WHERE campaign_id=$1 AND run_id=$2 ORDER BY finding_id LIMIT $3 OFFSET $4`, campaignID, runID, limit, offset)
	return refs, err
}
