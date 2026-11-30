package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"ffuuzz/internal/operations/contract"
	"ffuuzz/internal/operations/jobruntime"
)

type OperationStore struct{ db, control *sqlx.DB }

// SQL writes commit each accepted receipt before returning to the caller.
func (*OperationStore) PersistentOperations() {}

var _ jobruntime.DurableLedger = (*OperationStore)(nil)

// Caller-owned pools support maintenance and isolated tests. Application
// runtimes use Database.NewOperationStore to preserve reserved control capacity.
func NewOperationStore(db *sqlx.DB) *OperationStore { return &OperationStore{db: db, control: db} }
func (s *OperationStore) Claim(ctx context.Context, o jobruntime.Operation) (_ *jobruntime.Operation, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	// Legacy receipts and non-execution commands have no reserved run identity.
	columns, values := "", ""
	args := []any{o.ID, o.Kind, o.KeyHash, o.Fingerprint, o.Status, o.ResourceID, o.ErrorCode, o.CreatedAt, o.UpdatedAt}
	if o.RunID != "" {
		columns, values = ",run_id", ",$10"
		args = append(args, o.RunID)
	}
	result, err := s.write(ctx, o.Kind, `INSERT INTO operation_requests (id,kind,key_hash,fingerprint,status,resource_id,error_code,created_at,updated_at,result`+columns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'null'::jsonb`+values+`) ON CONFLICT (key_hash) DO NOTHING`, args...)
	if err != nil {
		return nil, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if n == 1 {
		return &o, true, nil
	}
	var previous jobruntime.Operation
	if err := s.control.GetContext(ctx, &previous, `SELECT * FROM operation_requests WHERE key_hash=$1`, o.KeyHash); err != nil {
		return nil, false, err
	}
	if previous.Fingerprint != o.Fingerprint || previous.Kind != o.Kind {
		return nil, false, contract.Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", contract.KindConflict)
	}
	return &previous, false, nil
}
func (s *OperationStore) Update(ctx context.Context, o jobruntime.Operation) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if !o.State().Valid() {
		return contract.Fail("OPERATION_STATE_CONFLICT", "operation no longer accepts this result", contract.KindConflict)
	}
	result, err := s.write(ctx, o.Kind, `UPDATE operation_requests SET status=$2,resource_id=$3,error_code=$4,updated_at=$5,result=$6::jsonb WHERE id=$1 AND (status=ANY($7::text[]) OR ($8 AND status=$2 AND resource_id=$3 AND error_code=$4 AND result=$6::jsonb))`, o.ID, o.Status, o.ResourceID, o.ErrorCode, o.UpdatedAt, jsonResult(o.Result), pq.Array(o.TransitionSources()), o.State().Terminal())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return contract.Fail("OPERATION_STATE_CONFLICT", "operation no longer accepts this result", contract.KindConflict)
	}
	return err
}

// Control-only writes use transaction-local routing; pooled connections never retain the mode.
// SQL triggers reject ordinary journal rows in this lane, including zero-size updates.
func (s *OperationStore) write(ctx context.Context, kind, query string, args ...any) (sql.Result, error) {
	if kind != "stop_campaign" && kind != "stop_crawl" && kind != "stop_grpc_campaign" {
		return s.db.ExecContext(ctx, query, args...)
	}
	tx, err := s.control.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SET LOCAL ffuuzz.control_operation='on'`); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
func (s *OperationStore) Get(ctx context.Context, id string) (_ *jobruntime.Operation, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var o jobruntime.Operation
	// Point reads keep accepted work observable even when data writers exhaust their pool.
	err := s.control.GetContext(ctx, &o, `SELECT * FROM operation_requests WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &o, err
}

func (s *OperationStore) Lookup(ctx context.Context, hash string) (_ *jobruntime.Operation, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var o jobruntime.Operation
	err := s.control.GetContext(ctx, &o, `SELECT * FROM operation_requests WHERE key_hash=$1`, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &o, err
}

// Recover never retries uncertain effects after a crash. The retained key
// prevents duplication; callers inspect the resource before requesting new work.
func (s *OperationStore) Recover(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE operation_requests SET status='INTERRUPTED',error_code='RESTARTED',updated_at=NOW() WHERE status IN ('QUEUED','RUNNING')`)
	return err
}

func jsonResult(data []byte) string {
	if len(data) == 0 {
		return "null"
	}
	return string(data)
}
