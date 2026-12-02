BEGIN;
DROP INDEX operation_requests_compaction;
DROP INDEX crawl_jobs_compaction;
DROP INDEX baseline_snapshots_expiration;
COMMIT;
