package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

type BaselineStore struct{ db *sqlx.DB }

func NewBaselineStore(database *sqlx.DB) *BaselineStore { return &BaselineStore{db: database} }

// Save never lets an older observation overwrite a newer concurrent write.
func (s *BaselineStore) Save(ctx context.Context, snapshot model.BaselineSnapshot) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := snapshot.Validate(); err != nil {
		return false, err
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}
	if len(data) > 64<<10 {
		return false, fmt.Errorf("baseline snapshot exceeds metadata limit")
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO baseline_snapshots (campaign_id, request_key, measured_at, measured_at_ns, expires_at, snapshot)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (campaign_id, request_key) DO UPDATE SET
		measured_at = EXCLUDED.measured_at, measured_at_ns = EXCLUDED.measured_at_ns, expires_at = EXCLUDED.expires_at, snapshot = EXCLUDED.snapshot
		WHERE baseline_snapshots.measured_at_ns <= EXCLUDED.measured_at_ns`, snapshot.CampaignID, snapshot.RequestKey, snapshot.MeasuredAt, snapshot.MeasuredAt.UnixNano(), snapshot.ExpiresAt, data)
	if err != nil {
		return false, fmt.Errorf("save baseline: %w", err)
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func decodeBaseline(data []byte) (*model.BaselineSnapshot, error) {
	if len(data) > 64<<10 {
		return nil, fmt.Errorf("stored baseline exceeds metadata limit")
	}
	var snapshot model.BaselineSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, fmt.Errorf("decode baseline: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (s *BaselineStore) Get(ctx context.Context, campaignID, requestKey string) (_ *model.BaselineSnapshot, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data []byte
	err := s.db.GetContext(ctx, &data, `SELECT snapshot FROM baseline_snapshots WHERE campaign_id = $1 AND request_key = $2`, campaignID, requestKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get baseline: %w", err)
	}
	snapshot, err := decodeBaseline(data)
	if err == nil && (snapshot.CampaignID != campaignID || snapshot.RequestKey != requestKey) {
		return nil, fmt.Errorf("stored baseline identity mismatch")
	}
	return snapshot, err
}

func (s *BaselineStore) List(ctx context.Context, campaignID string, limit, offset int) (_ []model.BaselineSnapshot, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, fmt.Errorf("invalid baseline pagination")
	}
	var rows [][]byte
	if err := s.db.SelectContext(ctx, &rows, `SELECT snapshot FROM baseline_snapshots WHERE campaign_id = $1 ORDER BY measured_at DESC, request_key LIMIT $2 OFFSET $3`, campaignID, limit, offset); err != nil {
		return nil, fmt.Errorf("list baselines: %w", err)
	}
	result := make([]model.BaselineSnapshot, 0, len(rows))
	for _, data := range rows {
		snapshot, err := decodeBaseline(data)
		if err != nil {
			return nil, err
		}
		if snapshot.CampaignID != campaignID {
			return nil, fmt.Errorf("stored baseline campaign mismatch")
		}
		result = append(result, *snapshot)
	}
	return result, nil
}
