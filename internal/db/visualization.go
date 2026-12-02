package db

import (
	"context"
	"fmt"

	"ffuuzz/internal/model"
)

// ListTimeline reads only bounded display metadata, using campaign/time indexes.
func (s *FindingStore) ListTimeline(ctx context.Context, campaignID string, limit, offset int) (_ []model.FindingTimelineItem, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, fmt.Errorf("invalid timeline pagination")
	}
	items := []model.FindingTimelineItem{}
	err := s.readSelect(ctx, &items, `SELECT id, created_at, type, status, severity,
		left(method,32) AS method, left(split_part(split_part(endpoint,'?',1),'#',1),512) AS endpoint,
		left(coalesce(mutation_type,''),128) AS mutation_type
		FROM findings WHERE campaign_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`, campaignID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("read finding timeline: %w", err)
	}
	return items, nil
}
