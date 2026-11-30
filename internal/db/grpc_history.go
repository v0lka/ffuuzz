package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jmoiron/sqlx"

	"ffuuzz/internal/model"
)

// A single bounded store keeps wire evidence outside ordinary HTTP artifacts.
type GRPCHistoryStore struct{ db *sqlx.DB }

func NewGRPCHistoryStore(db *sqlx.DB) *GRPCHistoryStore { return &GRPCHistoryStore{db: db} }
func (s *GRPCHistoryStore) Save(ctx context.Context, o model.GRPCObject) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(o.Data) > 16<<20 {
		return model.ErrStorageLimit
	}
	// New findings and their campaign aggregate share one idempotent commit.
	if o.Kind == "finding" {
		return s.saveFinding(ctx, o)
	}
	return writeGRPCObject(ctx, s.db, o)
}

func (s *GRPCHistoryStore) saveFinding(ctx context.Context, o model.GRPCObject) error {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Match the quota-before-row lock order used by every participating writer.
	if _, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return err
	}
	var exists bool
	if err := tx.GetContext(ctx, &exists, `SELECT EXISTS(SELECT 1 FROM grpc_objects WHERE id=$1)`, o.ID); err != nil {
		return err
	}
	if err := writeGRPCObject(ctx, tx, o); err != nil {
		return err
	}
	if !exists {
		result, err := tx.ExecContext(ctx, `UPDATE grpc_objects SET data=jsonb_set(data,'{findings}',to_jsonb(coalesce((data->>'findings')::int,0)+1)) WHERE id=NULLIF($1,'')::uuid AND kind='campaign'`, o.ParentID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return model.ErrGRPCNotFound
		}
	}
	return tx.Commit()
}

// Retries cannot reopen completed runs or erase a later reproduction result.
func writeGRPCObject(ctx context.Context, db sqlx.ExecerContext, o model.GRPCObject) error {
	result, err := db.ExecContext(ctx, `INSERT INTO grpc_objects(id,kind,parent_id,status,data,created_at) VALUES($1,$2,NULLIF($3,'')::uuid,$4,$5::jsonb,$6)
ON CONFLICT(id) DO UPDATE SET status=EXCLUDED.status,data=CASE
WHEN grpc_objects.kind='finding' AND
 (coalesce((grpc_objects.data->>'reproduction_revision')::bigint,0)>coalesce((EXCLUDED.data->>'reproduction_revision')::bigint,0)
 OR (coalesce((grpc_objects.data->>'reproduction_revision')::bigint,0)=0 AND coalesce((EXCLUDED.data->>'reproduction_revision')::bigint,0)=0
 AND coalesce((grpc_objects.data->>'reproduction_calls')::bigint,0)>0 AND coalesce((EXCLUDED.data->>'reproduction_calls')::bigint,0)=0))
THEN grpc_objects.data ELSE EXCLUDED.data END
WHERE grpc_objects.kind=EXCLUDED.kind AND grpc_objects.parent_id IS NOT DISTINCT FROM EXCLUDED.parent_id AND (grpc_objects.kind<>'campaign' OR
 ((grpc_objects.data->'run') IS NOT DISTINCT FROM (EXCLUDED.data->'run') AND
 (grpc_objects.status='RUNNING' OR (grpc_objects.status=EXCLUDED.status AND grpc_objects.data=EXCLUDED.data))))`, o.ID, o.Kind, o.ParentID, o.Status, string(o.Data), o.CreatedAt)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return model.ErrGRPCIdentityConflict
	}
	return err
}
func (s *GRPCHistoryStore) Get(ctx context.Context, kind, id string) (_ *model.GRPCObject, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var o model.GRPCObject
	err := s.db.GetContext(ctx, &o, `SELECT id,kind,COALESCE(parent_id::text,'') AS parent_id,status,data,created_at FROM grpc_objects WHERE kind=$1 AND id=$2`, kind, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}
func (s *GRPCHistoryStore) List(ctx context.Context, kind, parent string, limit, offset int) (_ []model.GRPCObject, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, errors.New("invalid gRPC page")
	}
	rows := []model.GRPCObject{}
	// Drop wire evidence inside SQL before materializing a page in application memory.
	err := s.db.SelectContext(ctx, &rows, `SELECT id,kind,COALESCE(parent_id::text,'') AS parent_id,status,
CASE kind WHEN 'recording' THEN (data-'target_url') || jsonb_build_object('exchange',(data->'exchange')-'requests'-'responses'-'request_metadata'-'response_headers'-'response_trailers'-'status_message'-'status_details')
WHEN 'finding' THEN data-'control'-'candidate'-'evidence' ELSE data END AS data,created_at FROM grpc_objects WHERE kind=$1 AND ($2='' OR parent_id=NULLIF($2,'')::uuid) ORDER BY created_at DESC,id LIMIT $3 OFFSET $4`, kind, parent, limit, offset)
	return rows, err
}
func (s *GRPCHistoryStore) Recover(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	// Recovery preserves the immutable manifest and never reissues target calls.
	_, err := s.db.ExecContext(ctx, `UPDATE grpc_objects SET status='INTERRUPTED',data=jsonb_set(data-'_reserve','{status}','"INTERRUPTED"') || jsonb_build_object('error_code','RESTARTED','completion_reason',$1::text,'finished_at',statement_timestamp(),'updated_at',statement_timestamp()) WHERE kind='campaign' AND status='RUNNING'`, model.RunProcessInterrupted)
	return err
}

// Captured calls can be matched to an explicitly imported or reflected catalog.
func (s *GRPCSchemaStore) FindByMethod(ctx context.Context, path string) (_ *model.GRPCSchema, storageErr error) {
	defer
	// A method name alone cannot choose safely between different schema versions.
	normalizeStorageError(&storageErr)

	ids := []string{}
	err := s.db.SelectContext(ctx, &ids, `SELECT id FROM grpc_schemas WHERE catalog->'methods' @> jsonb_build_array(jsonb_build_object('path',$1::text)) ORDER BY created_at DESC,id LIMIT 2`, path)
	if err != nil {
		return nil, err
	}
	if len(ids) != 1 {
		return nil, nil
	}
	return s.GetByID(ctx, ids[0])
}
