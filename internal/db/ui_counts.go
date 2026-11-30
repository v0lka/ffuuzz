package db

import "context"

// Count supplies summary totals without loading paginated objects or bodies.
func (s *RecordingStore) Count(ctx context.Context) (_ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var count int64
	err := s.db.GetContext(ctx, &count, `SELECT COUNT(*) FROM recordings`)
	return count, err
}

func (s *CampaignStore) Count(ctx context.Context, status string) (_ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var count int64
	query := `SELECT COUNT(*) FROM campaigns`
	var args []any
	if status != "" {
		query += ` WHERE status = $1`
		args = append(args, status)
	}
	err := s.db.GetContext(ctx, &count, query, args...)
	return count, err
}

func (s *FindingStore) Count(ctx context.Context) (_ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var count int64
	err := s.readGet(ctx, &count, `SELECT COUNT(*) FROM findings`)
	return count, err
}

// CountAnalysis measures campaign-wide enrichment coverage without loading payloads.
func (s *FindingStore) CountAnalysis(ctx context.Context, campaignID string) (_ int64, _ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row struct {
		Analyzed int64 `db:"analyzed"`
		Total    int64 `db:"total"`
	}
	err := s.db.GetContext(ctx, &row, `SELECT COUNT(*) FILTER (WHERE llm_analysis IS NOT NULL AND llm_analysis <> 'null'::jsonb) AS analyzed, COUNT(*) AS total FROM findings WHERE campaign_id = $1`, campaignID)
	return row.Analyzed, row.Total, err
}
