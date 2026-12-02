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

type CrawlStore struct{ db *sqlx.DB }

func NewCrawlStore(database *sqlx.DB) *CrawlStore { return &CrawlStore{db: database} }

func (s *CrawlStore) Create(ctx context.Context, job model.CrawlJob) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	b, err := marshalCrawlJob(job)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot) VALUES($1,$2,$3,$4,$5)`, job.ID, job.Status, job.CreatedAt, job.UpdatedAt, b)
	return err
}

func (s *CrawlStore) Update(ctx context.Context, job model.CrawlJob) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	b, err := marshalCrawlJob(job)
	if err != nil {
		return err
	}
	// A cancelled INSERT may have an uncertain outcome. A terminal upsert waits
	// for that same identity, also preserving a receipt when no row committed.
	if job.CompletedAt != nil {
		_, err := s.db.ExecContext(ctx, `INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(id) DO UPDATE SET status=EXCLUDED.status,updated_at=EXCLUDED.updated_at,snapshot=EXCLUDED.snapshot`, job.ID, job.Status, job.CreatedAt, job.UpdatedAt, b)
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE crawl_jobs SET status=$2,updated_at=$3,snapshot=$4 WHERE id=$1`, job.ID, job.Status, job.UpdatedAt, b)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("crawl job missing")
	}
	return nil
}

func (s *CrawlStore) GetByID(ctx context.Context, id string) (_ *model.CrawlJob, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var data []byte
	err := s.db.GetContext(ctx, &data, `SELECT jsonb_set(jsonb_set(j.snapshot,'{recording_ids}',captures.ids),'{stats,recorded}',to_jsonb(captures.count))
 FROM crawl_jobs j CROSS JOIN LATERAL (
  SELECT COALESCE(jsonb_agg(r.id ORDER BY r.created_at,r.id),'[]'::jsonb) AS ids,count(*) AS count
  FROM recordings r WHERE r.crawl_job_id=j.id
 ) captures WHERE j.id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var job model.CrawlJob
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, err
	}
	if job.ID != id {
		return nil, fmt.Errorf("crawl identity mismatch")
	}
	return &job, nil
}

// Recovery preserves collected recordings and marks interrupted work partial.
// Credentials are intentionally not persisted, so jobs are never auto-replayed.
func (s *CrawlStore) RecoverInterrupted(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `UPDATE crawl_jobs SET status='FAILED',updated_at=now(),snapshot=snapshot || jsonb_build_object('status','FAILED','updated_at',now(),'completed_at',now(),'partial',true,'messages',COALESCE(snapshot->'messages','[]'::jsonb) || '["server restarted during crawl"]'::jsonb) WHERE status IN ('QUEUED','RUNNING','STOPPING')`)
	return err
}

// Progress is outside the evidence budget, so every snapshot has a separate hard bound.
func marshalCrawlJob(job model.CrawlJob) ([]byte, error) {
	b, err := json.Marshal(job)
	if err != nil {
		return nil, err
	}
	if len(b) > 1<<20 {
		return nil, fmt.Errorf("crawl snapshot exceeds size limit")
	}
	return b, nil
}
