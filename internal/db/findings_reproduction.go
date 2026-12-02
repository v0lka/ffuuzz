package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Enqueue rotates the attempt token atomically with admission to the saved queue.
func (s *FindingStore) EnqueueReproduce(ctx context.Context, id string, runs int) (_ *model.ReproductionAttempt, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Task reservations use the same quota-first admission lock. Query their
	// state in a later statement, after any preceding admission has committed.
	if _, err = tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return nil, err
	}
	var status string
	err = tx.GetContext(ctx, &status, `SELECT COALESCE(reproduce_status,'') FROM findings WHERE id=$1 FOR UPDATE`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.ErrReproductionConflict
	}
	if err != nil {
		return nil, err
	}
	if status == string(model.ReproduceEnqueued) || status == string(model.ReproduceRunning) {
		return nil, model.ErrReproductionConflict
	}
	var taskOwned bool
	err = tx.GetContext(ctx, &taskOwned, `SELECT EXISTS(SELECT 1 FROM autopilot_reproduction_attempts
 WHERE finding_id=$1 AND state IN ('reserved','running','unknown'))`, id)
	if err != nil {
		return nil, err
	}
	if taskOwned {
		return nil, model.ErrReproductionConflict
	}
	attempt := &model.ReproductionAttempt{ID: uuid.NewString(), FindingID: id, Runs: runs, Status: model.ReproduceEnqueued}
	var accepted string
	err = tx.GetContext(ctx, &accepted, `UPDATE findings SET reproduce_status='ENQUEUED',reproduce_enqueued_at=NOW(),reproduce_runs=$2,reproduce_attempt_id=$3,reproduce_result=NULL
 WHERE id=$1 AND COALESCE(reproduce_status,'') NOT IN ('ENQUEUED','RUNNING') RETURNING reproduce_attempt_id`, id, runs, attempt.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.ErrReproductionConflict
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return attempt, nil
}

// Claim returns the saved generation; old workers cannot publish into a new one.
func (s *FindingStore) ClaimReproduction(ctx context.Context) (_ *model.ReproductionAttempt, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row struct {
		ID        string `db:"id"`
		AttemptID string `db:"reproduce_attempt_id"`
		Runs      int    `db:"reproduce_runs"`
	}
	err := s.db.GetContext(ctx, &row, `UPDATE findings SET reproduce_status='RUNNING'
 WHERE id=(SELECT id FROM findings WHERE reproduce_status='ENQUEUED' ORDER BY reproduce_enqueued_at ASC LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING id,reproduce_attempt_id,reproduce_runs`)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &model.ReproductionAttempt{ID: row.AttemptID, FindingID: row.ID, Runs: row.Runs, Status: model.ReproduceRunning}, nil
}

// Idempotent completion acknowledges only the same attempt and identical result.
func (s *FindingStore) CompleteReproduction(ctx context.Context, a model.ReproductionAttempt) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if !a.Status.Terminal() {
		return model.ErrReproductionConflict
	}
	data, err := json.Marshal(a.Result)
	if err != nil {
		return err
	}
	if len(data) > 24<<10 {
		return model.ErrStorageLimit
	}
	result, err := s.db.ExecContext(ctx, `UPDATE findings SET reproduce_status=$3,reproduce_result=$4
 WHERE id=$1 AND reproduce_attempt_id=$2 AND (reproduce_status='RUNNING' OR (reproduce_status=$3 AND reproduce_result=$4::jsonb))`, a.FindingID, a.ID, string(a.Status), data)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return model.ErrReproductionConflict
	}
	return nil
}

// Recovery changes only interrupted claims, preserving queued attempts and identities.
func (s *FindingStore) RecoverReproductions(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE findings SET reproduce_status='FAILED',reproduce_result=jsonb_build_object(
 'verdict','incomplete','error_code','PROCESS_INTERRUPTED',
 'runs',CASE WHEN reproduce_runs BETWEEN 1 AND 20 THEN reproduce_runs ELSE 3 END,
 'completed_runs',0,'matched_runs',0,'healthy_controls',0) WHERE reproduce_status='RUNNING'`)
	return err
}
