BEGIN;
-- Bounded housekeeping must find its next batch without scanning the entire history.
CREATE INDEX baseline_snapshots_expiration ON baseline_snapshots(expires_at,campaign_id,request_key);
CREATE INDEX crawl_jobs_compaction ON crawl_jobs(updated_at,id) WHERE status IN ('STOPPED','FINISHED','FAILED');
CREATE INDEX operation_requests_compaction ON operation_requests(updated_at,id)
 WHERE status IN ('COMPLETED','FAILED','INTERRUPTED') AND result<>'null'::jsonb;
COMMIT;
