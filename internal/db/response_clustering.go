package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

// ResponseClusterStore retains no raw documents or reusable vocabulary.
type ResponseClusterStore struct{ db *sqlx.DB }

func NewResponseClusterStore(db *sqlx.DB) *ResponseClusterStore { return &ResponseClusterStore{db: db} }

func (s *ResponseClusterStore) SaveResponseClusters(ctx context.Context, r model.ResponseClusterRun, items []model.ResponseClusterItem) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(items) > 200 || r.Selected != len(items) || r.Selected != r.Clustered+r.Excluded {
		return errors.New("invalid response cluster snapshot")
	}
	data, err := json.Marshal(struct {
		Summary model.ResponseClusterRun    `json:"summary"`
		Items   []model.ResponseClusterItem `json:"items"`
	}{r, items})
	if err != nil {
		return err
	}
	// A single quota-guarded insert commits summary and all assignments together.
	result, err := s.db.ExecContext(ctx, `INSERT INTO response_cluster_runs(id,campaign_id,created_at,data) SELECT $1,$2,$3,$4::jsonb WHERE EXISTS(SELECT 1 FROM campaigns WHERE id=$2) AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(($4::jsonb)->'items') AS item WHERE NOT EXISTS(SELECT 1 FROM findings f WHERE f.id=(item->>'finding_id')::uuid AND f.campaign_id=$2))`, r.ID, r.CampaignID, r.CreatedAt, string(data))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	return nil
}
func (s *ResponseClusterStore) GetResponseCluster(ctx context.Context, id string) (_ *model.ResponseClusterRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data []byte
	err := s.db.GetContext(ctx, &data, `SELECT data->'summary' FROM response_cluster_runs WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r model.ResponseClusterRun
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
func (s *ResponseClusterStore) ListResponseClusters(ctx context.Context, campaign string, limit, offset int) (_ []model.ResponseClusterRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT data->'summary' FROM response_cluster_runs WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.ResponseClusterRun, 0, len(data))
	for _, b := range data {
		var r model.ResponseClusterRun
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
func (s *ResponseClusterStore) ResponseClusterItems(ctx context.Context, id string, limit, offset int) (_ []model.ResponseClusterItem, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT item FROM response_cluster_runs r CROSS JOIN LATERAL jsonb_array_elements(r.data->'items') WITH ORDINALITY AS entries(item,ordinal) WHERE r.id=$1 ORDER BY ordinal LIMIT $2 OFFSET $3`, id, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.ResponseClusterItem, 0, len(data))
	for _, b := range data {
		var i model.ResponseClusterItem
		if err := json.Unmarshal(b, &i); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, nil
}
