package db

import (
	"context"
	"ffuuzz/internal/model"
)

// Both fields share one snapshot and only confirmed Critical findings qualify.
func (s *FindingStore) NotificationCounts(ctx context.Context, id string) (_ *model.CampaignNotifications, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var out model.CampaignNotifications
	err := s.db.GetContext(ctx, &out, `SELECT count(*) AS critical_count,
 COALESCE((SELECT id::text FROM findings WHERE campaign_id=$1 AND status='CONFIRMED' AND severity='CRITICAL' ORDER BY created_at DESC,id DESC LIMIT 1),'') AS latest_critical_id
 FROM findings WHERE campaign_id=$1 AND status='CONFIRMED' AND severity='CRITICAL'`, id)
	return &out, err
}
