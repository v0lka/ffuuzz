package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// MLTriageStore stores immutable advice independently from formal finding state.
type MLTriageStore struct{ db *sqlx.DB }

func NewMLTriageStore(db *sqlx.DB) *MLTriageStore { return &MLTriageStore{db: db} }

// A single statement selects latest revisions before filtering human labels.
func (s *MLTriageStore) TriageTrainingSnapshot(ctx context.Context, campaigns []string, limit int) (_ []model.FindingReview, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	err := s.db.SelectContext(ctx, &data, `SELECT data FROM (
 SELECT DISTINCT ON(r.finding_id) r.data,r.finding_id,r.revision
 FROM finding_reviews r JOIN findings f ON f.id=r.finding_id AND f.campaign_id=r.campaign_id
 WHERE r.campaign_id=ANY($1::uuid[]) ORDER BY r.finding_id,r.revision DESC
 ) latest WHERE data->>'label' IN ('true_positive','false_positive') ORDER BY finding_id LIMIT $2`, pq.Array(campaigns), limit)
	if err != nil {
		return nil, err
	}
	return decodeFindingReviews(data)
}

// Conflict reads return the original receipt; repeated training creates no row.
func (s *MLTriageStore) SaveTriageModel(ctx context.Context, m model.MLTriageStoredModel) (_ *model.MLTriageModelRecord, storageErr error) {
	defer normalizeStorageError(&storageErr)
	b, err := json.Marshal(m.Record)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO ml_triage_models(id,campaign_id,created_at,model_digest,summary,model_json,samples_json)
 VALUES($1,$2,$3,$4,$5::jsonb,$6,$7) ON CONFLICT(campaign_id,model_digest) DO NOTHING`, m.Record.ID, m.Record.CampaignID, m.Record.CreatedAt, m.Record.ModelDigest, string(b), string(m.ModelJSON), string(m.SamplesJSON))
	if err != nil {
		return nil, err
	}
	var data []byte
	if err = s.db.GetContext(ctx, &data, `SELECT summary FROM ml_triage_models WHERE campaign_id=$1 AND model_digest=$2`, m.Record.CampaignID, m.Record.ModelDigest); err != nil {
		return nil, err
	}
	var r model.MLTriageModelRecord
	if err = json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *MLTriageStore) GetTriageModel(ctx context.Context, id string) (_ *model.MLTriageStoredModel, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row struct {
		Summary     []byte `db:"summary"`
		ModelJSON   string `db:"model_json"`
		SamplesJSON string `db:"samples_json"`
	}
	err := s.db.GetContext(ctx, &row, `SELECT summary,model_json,samples_json FROM ml_triage_models WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r model.MLTriageModelRecord
	if err = json.Unmarshal(row.Summary, &r); err != nil {
		return nil, err
	}
	return &model.MLTriageStoredModel{Record: r, ModelJSON: json.RawMessage(row.ModelJSON), SamplesJSON: json.RawMessage(row.SamplesJSON)}, nil
}

// List methods never load private weights or training feature snapshots.
func (s *MLTriageStore) ListTriageModels(ctx context.Context, campaign string, limit, offset int) (_ []model.MLTriageModelRecord, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT summary FROM ml_triage_models WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.MLTriageModelRecord, 0, len(data))
	for _, b := range data {
		var r model.MLTriageModelRecord
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *MLTriageStore) SaveTriageRun(ctx context.Context, r model.MLTriageRun, items []model.MLTriageRunItem) (_ *model.MLTriageRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	b, err := json.Marshal(struct {
		Summary model.MLTriageRun       `json:"summary"`
		Items   []model.MLTriageRunItem `json:"items"`
	}{r, items})
	if err != nil {
		return nil, err
	}
	// The model/campaign join prevents cross-campaign associations even on direct store use.
	_, err = s.db.ExecContext(ctx, `INSERT INTO ml_triage_runs(id,campaign_id,model_id,created_at,input_sha256,data)
 SELECT $1,$2,$3,$4,$5,$6::jsonb FROM ml_triage_models WHERE id=$3 AND campaign_id=$2
 ON CONFLICT(campaign_id,input_sha256) DO NOTHING`, r.ID, r.CampaignID, r.ModelID, r.CreatedAt, r.InputSHA256, string(b))
	if err != nil {
		return nil, err
	}
	var data []byte
	if err = s.db.GetContext(ctx, &data, `SELECT data->'summary' FROM ml_triage_runs WHERE campaign_id=$1 AND input_sha256=$2`, r.CampaignID, r.InputSHA256); err != nil {
		return nil, err
	}
	var got model.MLTriageRun
	if err = json.Unmarshal(data, &got); err != nil {
		return nil, err
	}
	return &got, nil
}

func (s *MLTriageStore) GetTriageRun(ctx context.Context, id string) (_ *model.MLTriageRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data []byte
	err := s.db.GetContext(ctx, &data, `SELECT data->'summary' FROM ml_triage_runs WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r model.MLTriageRun
	if err = json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *MLTriageStore) ListTriageRuns(ctx context.Context, campaign string, limit, offset int) (_ []model.MLTriageRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT data->'summary' FROM ml_triage_runs WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.MLTriageRun, 0, len(data))
	for _, b := range data {
		var r model.MLTriageRun
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *MLTriageStore) TriageRunItems(ctx context.Context, id string, limit, offset int) (_ []model.MLTriageRunItem, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT item FROM ml_triage_runs r CROSS JOIN LATERAL jsonb_array_elements(r.data->'items') WITH ORDINALITY AS entries(item,ordinal) WHERE r.id=$1 ORDER BY ordinal LIMIT $2 OFFSET $3`, id, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.MLTriageRunItem, 0, len(data))
	for _, b := range data {
		var r model.MLTriageRunItem
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
