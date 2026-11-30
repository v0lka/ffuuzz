package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// Pending reads stay on the primary and project only data used by grouping.
func (s *FindingStore) ListUngroupedConfirmed(ctx context.Context, campaignID string, limit int) (_ []model.Finding, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit < 1 || limit > 500 {
		return nil, fmt.Errorf("invalid grouping batch")
	}
	type row struct {
		ID           string            `db:"id"`
		CampaignID   string            `db:"campaign_id"`
		Type         model.FindingType `db:"type"`
		Method       string            `db:"method"`
		Endpoint     string            `db:"endpoint"`
		MutationType string            `db:"mutation_type"`
		Details      []byte            `db:"details"`
	}
	var rows []row
	err := s.db.SelectContext(ctx, &rows, `SELECT id,campaign_id,type,left(method,32) AS method,
 CASE WHEN octet_length(endpoint)<=8192 THEN endpoint ELSE '/overlong/'||id::text END AS endpoint,left(coalesce(mutation_type,''),128) AS mutation_type,
 jsonb_build_object('grouping',details->'grouping','rule_id',details->'rule_id','http_status',details->'http_status') AS details
 FROM findings WHERE group_id IS NULL AND status='CONFIRMED' AND ($1::uuid IS NULL OR campaign_id=$1::uuid)
 ORDER BY campaign_id,created_at,id LIMIT $2`, nilUUID(campaignID), limit)
	if err != nil {
		return nil, err
	}
	out := make([]model.Finding, 0, len(rows))
	for _, r := range rows {
		f := model.Finding{ID: r.ID, CampaignID: r.CampaignID, Type: r.Type, Method: r.Method, Endpoint: r.Endpoint, MutationType: r.MutationType}
		if err := json.Unmarshal(r.Details, &f.Details); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func nilUUID(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// One statement updates a bounded batch and does not overwrite an assigned group.
func (s *FindingStore) UpdateFindingGroups(ctx context.Context, assignments map[string]string) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(assignments) == 0 {
		return nil
	}
	if len(assignments) > 500 {
		return fmt.Errorf("invalid grouping batch")
	}
	ids, groups := make([]string, 0, len(assignments)), make([]string, 0, len(assignments))
	for id, group := range assignments {
		ids = append(ids, id)
		groups = append(groups, group)
	}
	_, err := s.db.ExecContext(ctx, strings.TrimSpace(`UPDATE findings f SET group_id=batch.group_id
 FROM unnest($1::uuid[],$2::uuid[]) AS batch(id,group_id)
 WHERE f.id=batch.id AND f.group_id IS NULL AND f.status='CONFIRMED'`), pq.Array(ids), pq.Array(groups))
	return err
}
