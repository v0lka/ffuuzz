package db

import (
	"context"
	"database/sql"
	"errors"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"github.com/jmoiron/sqlx"
)

// LLMReportStore arbitrates admission, cancellation and terminal writes in SQL.
type LLMReportStore struct{ db *sqlx.DB }

func NewLLMReportStore(db *sqlx.DB) *LLMReportStore { return &LLMReportStore{db: db} }

// Reserved quota bytes never enter application records or protocol responses.
const llmReportColumns = `id,campaign_id,status,advisory,selected,source_as_of,created_at,updated_at,deadline_at,finished_at,input_sha256,prompt_version,model_requested,model_used,error_code,outcome_unknown,content,key_hash,fingerprint,input_json`

func (s *LLMReportStore) LookupLLMReport(ctx context.Context, key string) (_ *model.LLMReport, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var r model.LLMReport
	err := s.db.GetContext(ctx, &r, `SELECT `+llmReportColumns+` FROM llm_reports WHERE key_hash=$1`, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

// One admission lock serializes competing processes; retries consume no slot.
func (s *LLMReportStore) CreateLLMReport(ctx context.Context, r model.LLMReport) (_ *model.LLMReport, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(736981274)`); err != nil {
		return nil, false, err
	}
	var old model.LLMReport
	err = tx.GetContext(ctx, &old, `SELECT `+llmReportColumns+` FROM llm_reports WHERE key_hash=$1`, r.KeyHash)
	if err == nil {
		if old.Fingerprint != r.Fingerprint {
			return nil, false, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", contract.KindConflict)
		}
		return &old, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	var active int
	if err = tx.GetContext(ctx, &active, `SELECT COUNT(*) FROM llm_reports WHERE status IN ('queued','running')`); err != nil {
		return nil, false, err
	}
	if active >= 2 {
		return nil, false, contract.Fail("LLM_REPORT_BUSY", "two LLM reports are already active", contract.KindBusy)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO llm_reports(id,campaign_id,status,selected,source_as_of,created_at,updated_at,deadline_at,input_sha256,prompt_version,model_requested,key_hash,fingerprint,input_json) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, r.ID, r.CampaignID, r.Status, r.Selected, r.SourceAsOf, r.CreatedAt, r.UpdatedAt, r.DeadlineAt, r.InputSHA256, r.PromptVersion, r.ModelRequested, r.KeyHash, r.Fingerprint, string(r.Input))
	if err != nil {
		return nil, false, err
	}
	return &r, true, tx.Commit()
}

func (s *LLMReportStore) GetLLMReport(ctx context.Context, id string) (_ *model.LLMReport, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var r model.LLMReport
	err := s.db.GetContext(ctx, &r, `SELECT `+llmReportColumns+` FROM llm_reports WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

// History omits private inputs and potentially long generated prose.
func (s *LLMReportStore) ListLLMReports(ctx context.Context, campaign string, limit, offset int) (_ []model.LLMReport, storageErr error) {
	defer normalizeStorageError(&storageErr)
	out := []model.LLMReport{}
	err := s.db.SelectContext(ctx, &out, `SELECT id,campaign_id,status,advisory,selected,source_as_of,created_at,updated_at,deadline_at,finished_at,input_sha256,prompt_version,model_requested,model_used,error_code,outcome_unknown FROM llm_reports WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset)
	return out, err
}

// A queued job may be claimed once; cancellation and recovery fence late workers.
func (s *LLMReportStore) ClaimLLMReport(ctx context.Context, id string) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	r, err := s.db.ExecContext(ctx, `UPDATE llm_reports SET status='running',updated_at=NOW() WHERE id=$1 AND status='queued' AND deadline_at>NOW()`, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// Terminal output wins only while running; an accepted cancellation cannot be undone.
func (s *LLMReportStore) FinishLLMReport(ctx context.Context, r model.LLMReport) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if r.Status != "succeeded" && r.Status != "failed" && r.Status != "interrupted" {
		return errors.New("invalid report completion")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE llm_reports SET status=$2,content=$3,model_used=$4,error_code=$5,outcome_unknown=$6,storage_reserve='',updated_at=NOW(),finished_at=NOW() WHERE id=$1 AND (status='running' OR (status='queued' AND $2='interrupted'))`, r.ID, r.Status, r.Content, r.ModelUsed, r.ErrorCode, r.OutcomeUnknown)
	return err
}

func (s *LLMReportStore) CancelLLMReport(ctx context.Context, id string) (_ *model.LLMReport, storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE llm_reports SET status='cancelled',error_code='CANCELED',outcome_unknown=(status='running'),storage_reserve='',updated_at=NOW(),finished_at=NOW() WHERE id=$1 AND status IN ('queued','running')`, id)
	if err != nil {
		return nil, err
	}
	return s.GetLLMReport(ctx, id)
}

// A restart records uncertainty and never repeats an external model effect.
func (s *LLMReportStore) Recover(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE llm_reports SET outcome_unknown=(status='running'),status='interrupted',error_code='RESTARTED',storage_reserve='',updated_at=NOW(),finished_at=NOW() WHERE status IN ('queued','running')`)
	return err
}
