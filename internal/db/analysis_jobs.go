package db

import (
	"context"
	"database/sql"
	"errors"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Job and item writes share the quota lock before taking their parent row lock.
type AnalysisJobStore struct{ db *sqlx.DB }

func NewAnalysisJobStore(d *sqlx.DB) *AnalysisJobStore { return &AnalysisJobStore{db: d} }

const jobColumns = `id,campaign_id,status,mode,retry_of,model_requested,created_at,updated_at,finished_at,deadline_at,cancel_requested,stop_reason,error_code,total,queued,running,succeeded,failed,skipped,cancelled,interrupted`

// Retry receipts remain readable when their old backend has been disabled.
func (s *AnalysisJobStore) LookupAnalysisBatch(ctx context.Context, key, fingerprint string) (_ *model.AnalysisJob, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var old struct {
		model.AnalysisJob
		Fingerprint string `db:"fingerprint"`
	}
	err := s.db.GetContext(ctx, &old, `SELECT `+jobColumns+`,fingerprint FROM analysis_jobs WHERE key_hash=$1`, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return matchBatchReceipt(old.AnalysisJob, old.Fingerprint, fingerprint)
}

// Older retries hashed the original UUID spelling. Verify both complete fingerprints.
func matchBatchReceipt(job model.AnalysisJob, saved, requested string) (*model.AnalysisJob, error) {
	if saved != requested {
		parent, err := uuid.Parse(job.RetryOf)
		retry := model.AnalysisBatchInput{Mode: "reanalyze"}
		if err != nil || parent.String() == job.RetryOf ||
			saved != retry.Fingerprint(job.RetryOf) || requested != retry.Fingerprint(parent.String()) {
			return nil, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was used with different arguments", contract.KindConflict)
		}
	}
	canonicalizeBatchParent(&job)
	return &job, nil
}

// Expose the canonical parent while retaining the stored spelling for receipt matching.
func canonicalizeBatchParent(job *model.AnalysisJob) {
	if parent, err := uuid.Parse(job.RetryOf); err == nil {
		job.RetryOf = parent.String()
	}
}

func (s *AnalysisJobStore) GetBatch(ctx context.Context, id string) (_ *model.AnalysisJob, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var j model.AnalysisJob
	err := s.db.GetContext(ctx, &j, `SELECT `+jobColumns+` FROM analysis_jobs WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	canonicalizeBatchParent(&j)
	return &j, err
}
func (s *AnalysisJobStore) ListBatches(ctx context.Context, campaign string, limit, offset int) (_ []model.AnalysisJob, storageErr error) {
	defer normalizeStorageError(&storageErr)
	out := []model.AnalysisJob{}
	err := s.db.SelectContext(ctx, &out, `SELECT `+jobColumns+` FROM analysis_jobs WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset)
	for i := range out {
		canonicalizeBatchParent(&out[i])
	}
	return out, err
}
func (s *AnalysisJobStore) BatchItems(ctx context.Context, id string, limit, offset int) (_ []model.AnalysisJobItem, storageErr error) {
	defer normalizeStorageError(&storageErr)
	out := []model.AnalysisJobItem{}
	err := s.db.SelectContext(ctx, &out, `SELECT * FROM analysis_job_items WHERE job_id=$1 ORDER BY ordinal LIMIT $2 OFFSET $3`, id, limit, offset)
	return out, err
}

// Selection, limits and idempotency are decided in one primary transaction.
func (s *AnalysisJobStore) CreateBatch(ctx context.Context, j model.AnalysisJob, in model.AnalysisBatchInput, key, fingerprint string) (_ *model.AnalysisJob, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = learningLock(ctx, tx); err != nil {
		return nil, false, err
	}
	var old struct {
		model.AnalysisJob
		Fingerprint string `db:"fingerprint"`
	}
	err = tx.GetContext(ctx, &old, `SELECT `+jobColumns+`,fingerprint FROM analysis_jobs WHERE key_hash=$1`, key)
	if err == nil {
		stored, err := matchBatchReceipt(old.AnalysisJob, old.Fingerprint, fingerprint)
		return stored, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	var exists bool
	if err = tx.GetContext(ctx, &exists, `SELECT EXISTS(SELECT 1 FROM campaigns WHERE id=$1)`, j.CampaignID); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, contract.Fail("NOT_FOUND", "campaign not found", contract.KindNotFound)
	}
	var active int
	var same bool
	if err = tx.GetContext(ctx, &active, `SELECT count(*) FROM analysis_jobs WHERE status IN ('queued','running')`); err != nil {
		return nil, false, err
	}
	if err = tx.GetContext(ctx, &same, `SELECT EXISTS(SELECT 1 FROM analysis_jobs WHERE campaign_id=$1 AND status IN ('queued','running'))`, j.CampaignID); err != nil {
		return nil, false, err
	}
	if active >= 2 || same {
		return nil, false, contract.Fail("ANALYSIS_BUSY", "campaign analysis is active or the global analysis limit was reached", contract.KindConflict)
	}
	var ids []string
	if j.RetryOf != "" {
		var parent model.AnalysisJob
		if err = tx.GetContext(ctx, &parent, `SELECT `+jobColumns+` FROM analysis_jobs WHERE id=$1 AND campaign_id=$2 FOR UPDATE`, j.RetryOf, j.CampaignID); err != nil {
			return nil, false, err
		}
		if !parent.Terminal() {
			return nil, false, contract.Fail("BATCH_NOT_TERMINAL", "stop or finish the previous job before retrying", contract.KindConflict)
		}
		err = tx.SelectContext(ctx, &ids, `SELECT finding_id::text FROM analysis_job_items WHERE job_id=$1 AND status IN ('failed','cancelled','interrupted') ORDER BY ordinal LIMIT 10001`, j.RetryOf)
	} else if len(in.FindingIDs) > 0 {
		ids = in.FindingIDs
		var count int
		if err = tx.GetContext(ctx, &count, `SELECT count(*) FROM findings WHERE campaign_id=$1 AND id=ANY($2::uuid[])`, j.CampaignID, pq.Array(ids)); err != nil {
			return nil, false, err
		}
		if count != len(ids) {
			return nil, false, contract.Fail("INVALID_SELECTION", "every finding must belong to the campaign", contract.KindUnprocessable)
		}
	} else {
		err = tx.SelectContext(ctx, &ids, `SELECT id::text FROM findings WHERE campaign_id=$1 AND status='UNCONFIRMED' ORDER BY created_at,id LIMIT 10001`, j.CampaignID)
	}
	if err != nil {
		return nil, false, err
	}
	if len(ids) > 10000 {
		return nil, false, contract.Fail("BATCH_TOO_LARGE", "select at most 10000 findings", contract.KindUnprocessable)
	}
	j.Total, j.Queued = len(ids), len(ids)
	if len(ids) == 0 {
		j.Status = j.CompletionStatus()
		j.FinishedAt = &j.CreatedAt
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO analysis_jobs(id,campaign_id,key_hash,fingerprint,status,mode,retry_of,model_requested,created_at,updated_at,finished_at,deadline_at,total,queued) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10,$11,$12,$12)`, j.ID, j.CampaignID, key, fingerprint, j.Status, j.Mode, j.RetryOf, j.ModelRequested, j.CreatedAt, j.FinishedAt, j.DeadlineAt, j.Total)
	if err != nil {
		return nil, false, err
	}
	if len(ids) > 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO analysis_job_items(job_id,ordinal,finding_id,status,updated_at) SELECT $1,ordinality-1,finding_id::uuid,'queued',$3 FROM unnest($2::text[]) WITH ORDINALITY AS selected(finding_id,ordinality)`, j.ID, pq.Array(ids), j.CreatedAt)
		if err != nil {
			return nil, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, err
	}
	return &j, true, nil
}

// Counter deltas and terminal job state commit with the item transition.
func finishBatchItemTx(ctx context.Context, tx *sqlx.Tx, id string, ordinal int, status, code string, unknown bool) error {
	var old string
	if err := tx.GetContext(ctx, &old, `SELECT status FROM analysis_job_items WHERE job_id=$1 AND ordinal=$2 FOR UPDATE`, id, ordinal); err != nil {
		return err
	}
	if !model.JobState(old).Active() {
		return contract.Fail("ITEM_TERMINAL", "analysis item already has a terminal result", contract.KindConflict)
	}
	if !(model.AnalysisJobItem{Status: old}).CanFinishAs(status) {
		return contract.Fail("INVALID_STATE", "invalid analysis item result", contract.KindUnprocessable)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE analysis_job_items SET status=$3,error_code=$4,outcome_unknown=$5,updated_at=now() WHERE job_id=$1 AND ordinal=$2`, id, ordinal, status, code, unknown); err != nil {
		return err
	}
	var job model.AnalysisJob
	if err := tx.GetContext(ctx, &job, `UPDATE analysis_jobs SET queued=queued-($2='queued')::int,running=running-($2='running')::int,succeeded=succeeded+($3='succeeded')::int,failed=failed+($3='failed')::int,skipped=skipped+($3='skipped')::int,cancelled=cancelled+($3='cancelled')::int,interrupted=interrupted+($3='interrupted')::int,updated_at=now() WHERE id=$1 RETURNING `+jobColumns, id, old, status); err != nil {
		return err
	}
	if result := job.CompletionStatus(); result != "" {
		_, err := tx.ExecContext(ctx, `UPDATE analysis_jobs SET status=$2,finished_at=now(),updated_at=now() WHERE id=$1 AND queued=0 AND running=0`, id, result)
		return err
	}
	return nil
}

func (s *AnalysisJobStore) ClaimBatchItem(ctx context.Context, id string) (_ *model.AnalysisJobItem, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = learningLock(ctx, tx); err != nil {
		return nil, err
	}
	var j model.AnalysisJob
	if err = tx.GetContext(ctx, &j, `SELECT `+jobColumns+` FROM analysis_jobs WHERE id=$1 FOR UPDATE`, id); err != nil {
		return nil, err
	}
	if j.Terminal() || j.CancelRequested {
		return nil, nil
	}
	// A running final item is busy even when no queued rows remain.
	if j.Running > 0 {
		return nil, contract.Fail("ANALYSIS_BUSY", "job already has a running item", contract.KindConflict)
	}
	var item model.AnalysisJobItem
	err = tx.GetContext(ctx, &item, `SELECT * FROM analysis_job_items WHERE job_id=$1 AND status='queued' ORDER BY ordinal LIMIT 1 FOR UPDATE`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE analysis_job_items SET status='running',updated_at=now() WHERE job_id=$1 AND ordinal=$2`, id, item.Ordinal); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE analysis_jobs SET status='running',queued=queued-1,running=running+1,updated_at=now() WHERE id=$1`, id); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	item.Status = "running"
	return &item, nil
}

func (s *AnalysisJobStore) FinishBatchItem(ctx context.Context, id string, ordinal int, status, code string, unknown bool) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = learningLock(ctx, tx); err != nil {
		return err
	}
	if err = finishBatchItemTx(ctx, tx, id, ordinal, status, code, unknown); err != nil {
		return err
	}
	return tx.Commit()
}

// A requested stop preserves successes; forced interruption fences old runs.
func (s *AnalysisJobStore) StopBatch(ctx context.Context, id, reason, code string, force bool) (_ *model.AnalysisJob, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = learningLock(ctx, tx); err != nil {
		return nil, err
	}
	var j model.AnalysisJob
	if err = tx.GetContext(ctx, &j, `SELECT `+jobColumns+` FROM analysis_jobs WHERE id=$1 FOR UPDATE`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if j.Terminal() {
		canonicalizeBatchParent(&j)
		return &j, nil
	}
	if j.StopReason != "" {
		reason, code = j.StopReason, j.ErrorCode
	}
	if _, err = tx.ExecContext(ctx, `UPDATE analysis_jobs SET cancel_requested=true,stop_reason=$2,error_code=$3,updated_at=now() WHERE id=$1`, id, reason, code); err != nil {
		return nil, err
	}
	if force {
		// Never allow a late completion to overwrite a recovered uncertain run.
		_, err = tx.ExecContext(ctx, `UPDATE finding_analysis_runs SET status='interrupted',data=(data-'_reserve') || jsonb_build_object('status','interrupted','error_code',$2::text,'completed_at',now()) WHERE status='running' AND id::text IN(SELECT analysis_id FROM analysis_job_items WHERE job_id=$1 AND status='running')`, id, code)
		if err != nil {
			return nil, err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE analysis_job_items SET status=$3,error_code=$4,outcome_unknown=(analysis_id<>''),updated_at=now() WHERE job_id=$1 AND (status='queued' OR ($2 AND status='running'))`, id, force, reason, code)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	// Return the committed transition without requiring a second database read.
	err = tx.GetContext(ctx, &j, `UPDATE analysis_jobs SET queued=0,running=CASE WHEN $2 THEN 0 ELSE running END,cancelled=cancelled+CASE WHEN $3='cancelled' THEN $4::int ELSE 0 END,interrupted=interrupted+CASE WHEN $3='interrupted' THEN $4::int ELSE 0 END,status=CASE WHEN $2 OR running=0 THEN $3 ELSE status END,finished_at=CASE WHEN $2 OR running=0 THEN now() ELSE finished_at END,updated_at=now() WHERE id=$1 RETURNING `+jobColumns, id, force, reason, n)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	canonicalizeBatchParent(&j)
	return &j, nil
}

// Restart recovery never dispatches model effects or resumes an uncertain item.
func (s *AnalysisJobStore) RecoverBatches(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	var ids []string
	if err := s.db.SelectContext(ctx, &ids, `SELECT id::text FROM analysis_jobs WHERE status IN ('queued','running') ORDER BY created_at`); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.StopBatch(ctx, id, "interrupted", "RESTARTED", true); err != nil {
			return err
		}
	}
	return nil
}
