package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"github.com/jmoiron/sqlx"
)

// LearningStore owns immutable review revisions and analysis input snapshots.
type LearningStore struct{ db *sqlx.DB }

func NewLearningStore(db *sqlx.DB) *LearningStore { return &LearningStore{db: db} }

// Follow the quota trigger lock order before taking a finding row lock.
func learningLock(ctx context.Context, tx *sqlx.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`)
	return err
}

func (s *LearningStore) AddReview(ctx context.Context, campaign string, r model.FindingReview, expected int) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := learningLock(ctx, tx); err != nil {
		return err
	}
	var id string
	if err := tx.GetContext(ctx, &id, `SELECT id FROM findings WHERE id=$1 AND campaign_id=$2 FOR UPDATE`, r.FindingID, campaign); err != nil {
		return err
	}
	var revision int
	if err := tx.GetContext(ctx, &revision, `SELECT COALESCE(MAX(revision),0) FROM finding_reviews WHERE finding_id=$1`, r.FindingID); err != nil {
		return err
	}
	if revision != expected || r.Revision != expected+1 {
		return model.ErrReviewConflict
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO finding_reviews(id,campaign_id,finding_id,revision,created_at,data) VALUES($1,$2,$3,$4,$5,$6::jsonb)`, r.ID, campaign, r.FindingID, r.Revision, r.CreatedAt, string(data))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *LearningStore) ListReviews(ctx context.Context, id string, limit, offset int) (_ []model.FindingReview, storageErr error) {
	defer normalizeStorageError(&storageErr)
	return s.reviewRows(ctx, `SELECT data FROM finding_reviews WHERE finding_id=$1 ORDER BY revision DESC LIMIT $2 OFFSET $3`, id, limit, offset)
}
func (s *LearningStore) ListReviewed(ctx context.Context, campaign string, limit, offset int) (_ []model.FindingReview, storageErr error) {
	defer
	// Apply the label filter after selecting the latest revision: an unknown
	// revision removes a previously labeled example from subsequent exports.
	normalizeStorageError(&storageErr)

	return s.reviewRows(ctx, `SELECT data FROM (SELECT DISTINCT ON(finding_id) data,created_at,id FROM finding_reviews WHERE campaign_id=$1 ORDER BY finding_id,revision DESC) latest WHERE data->>'label' IN ('true_positive','false_positive') AND data ? 'features' ORDER BY created_at,id LIMIT $2 OFFSET $3`, campaign, limit, offset)
}
func (s *LearningStore) reviewRows(ctx context.Context, query string, id string, limit, offset int) ([]model.FindingReview, error) {
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, query, id, limit, offset); err != nil {
		return nil, err
	}
	return decodeFindingReviews(data)
}

// Both review readers preserve row order and reject an invalid JSON page whole.
func decodeFindingReviews(data [][]byte) ([]model.FindingReview, error) {
	out := make([]model.FindingReview, 0, len(data))
	for _, b := range data {
		var r model.FindingReview
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *LearningStore) BeginAnalysis(ctx context.Context, campaign string, r model.AnalysisRun) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	input := string(r.Input)
	r.Input = nil
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// Reserve result space up front so a full logical quota cannot discard an
	// already completed model call. The safe input remains unchanged at finish.
	var executor interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
		GetContext(context.Context, any, string, ...any) error
	} = s.db
	var tx *sqlx.Tx
	if r.BatchJobID != "" {
		tx, err = s.db.BeginTxx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		executor = tx
		if err = learningLock(ctx, tx); err != nil {
			return err
		}
		var allowed bool
		if err = tx.GetContext(ctx, &allowed, `SELECT NOT cancel_requested AND status='running' FROM analysis_jobs WHERE id=$1 AND campaign_id=$2 FOR UPDATE`, r.BatchJobID, campaign); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return contract.Fail("NOT_FOUND", "analysis job no longer exists", contract.KindNotFound)
			}
			return err
		}
		if !allowed {
			return contract.Fail("CANCELED", "analysis job has been stopped", contract.KindConflict)
		}
		result, gateErr := tx.ExecContext(ctx, `UPDATE analysis_job_items SET analysis_id=$4,updated_at=now() WHERE job_id=$1 AND ordinal=$2 AND finding_id=$3 AND status='running' AND analysis_id=''`, r.BatchJobID, r.BatchOrdinal, r.FindingID, r.ID)
		if gateErr != nil {
			return gateErr
		}
		n, gateErr := result.RowsAffected()
		if gateErr != nil {
			return gateErr
		}
		if n != 1 {
			return contract.Fail("ANALYSIS_BUSY", "item no longer accepts a model invocation", contract.KindConflict)
		}
	}
	result, err := executor.ExecContext(ctx, `INSERT INTO finding_analysis_runs(id,campaign_id,finding_id,status,started_at,data,input_json) SELECT $1,$2,$3,'running',$4,$5::jsonb || jsonb_build_object('_reserve',repeat(' ',264192)),$6 FROM findings WHERE id=$3 AND campaign_id=$2 ON CONFLICT(id) DO NOTHING`, r.ID, campaign, r.FindingID, r.StartedAt, string(data), input)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		// Lost acknowledgement retries must match the original immutable input exactly.
		var same bool
		if err := executor.GetContext(ctx, &same, `SELECT campaign_id=$2 AND finding_id=$3 AND status='running' AND data-'_reserve'=$4::jsonb AND input_json=$5 FROM finding_analysis_runs WHERE id=$1`, r.ID, campaign, r.FindingID, string(data), input); err != nil {
			// A deleted source cannot commit an analysis; do not retry it as an outage.
			if errors.Is(err, sql.ErrNoRows) {
				return contract.Fail("NOT_FOUND", "analysis source no longer exists", contract.KindNotFound)
			}
			return err
		}
		if !same {
			return contract.Fail("ANALYSIS_STATE_CONFLICT", "analysis receipt has different inputs or state", contract.KindConflict)
		}
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

func (s *LearningStore) FinishAnalysis(ctx context.Context, r model.AnalysisRun) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	terminal := map[string]any{"status": r.Status, "completed_at": r.CompletedAt, "model_used": r.ModelUsed, "error_code": r.ErrorCode}
	if r.Analysis != nil {
		terminal["analysis"] = r.Analysis
	}
	data, err := json.Marshal(terminal)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := learningLock(ctx, tx); err != nil {
		return err
	}
	var row struct {
		FindingID string `db:"finding_id"`
		Sequence  int64  `db:"sequence"`
	}
	err = tx.GetContext(ctx, &row, `UPDATE finding_analysis_runs SET status=$2,data=(data-'_reserve') || $3::jsonb WHERE id=$1 AND status='running' RETURNING finding_id,sequence`, r.ID, r.Status, string(data))
	// A committed result may lose its acknowledgement; recognize only the same outcome.
	if errors.Is(err, sql.ErrNoRows) {
		var same bool
		if err := tx.GetContext(ctx, &same, `SELECT status=$2 AND data @> $3::jsonb FROM finding_analysis_runs WHERE id=$1`, r.ID, r.Status, string(data)); err != nil {
			return err
		}
		if !same {
			return contract.Fail("ANALYSIS_STATE_CONFLICT", "analysis already has a different terminal outcome", contract.KindConflict)
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if r.Status == "succeeded" {
		analysis, marshalErr := json.Marshal(r.Analysis)
		if marshalErr != nil {
			return marshalErr
		}
		// Completion order cannot replace a newer successful invocation with an
		// older one. Both immutable runs remain available in history.
		_, err = tx.ExecContext(ctx, `UPDATE findings SET llm_analysis=$2::jsonb WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM finding_analysis_runs WHERE finding_id=$1 AND sequence>$3 AND status='succeeded')`, row.FindingID, string(analysis), row.Sequence)
		if err != nil {
			return err
		}
	}
	if r.BatchJobID != "" {
		var stop string
		if err = tx.GetContext(ctx, &stop, `SELECT stop_reason FROM analysis_jobs WHERE id=$1 FOR UPDATE`, r.BatchJobID); err != nil {
			return err
		}
		state, unknown := r.BatchResult(stop)
		if err = finishBatchItemTx(ctx, tx, r.BatchJobID, r.BatchOrdinal, state, r.ErrorCode, unknown); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *LearningStore) ListAnalyses(ctx context.Context, id string, limit, offset int) (_ []model.AnalysisRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data [][]byte
	if err := s.db.SelectContext(ctx, &data, `SELECT data-'input'-'_reserve' AS data FROM finding_analysis_runs WHERE finding_id=$1 ORDER BY sequence DESC LIMIT $2 OFFSET $3`, id, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.AnalysisRun, 0, len(data))
	for _, b := range data {
		var r model.AnalysisRun
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *LearningStore) Recover(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE finding_analysis_runs SET status='interrupted',data=(data-'_reserve') || jsonb_build_object('status','interrupted','error_code','RESTARTED','completed_at',now()) WHERE status='running'`)
	return err
}

func (s *LearningStore) GetAnalysis(ctx context.Context, findingID, id string) (_ *model.AnalysisRun, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row struct {
		Data  []byte `db:"data"`
		Input string `db:"input_json"`
	}
	err := s.db.GetContext(ctx, &row, `SELECT data-'_reserve' AS data,input_json FROM finding_analysis_runs WHERE finding_id=$1 AND id=$2`, findingID, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r model.AnalysisRun
	if err := json.Unmarshal(row.Data, &r); err != nil {
		return nil, err
	}
	if row.Input != "" {
		r.Input = json.RawMessage(row.Input)
	}
	return &r, nil
}
