BEGIN;
-- Capture provenance is committed with the recording, independently of progress snapshots.
SELECT id FROM storage_budget WHERE id FOR UPDATE;
CREATE TEMP TABLE crawl_provenance_before ON COMMIT DROP AS
 SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0)::bigint AS bytes,
 (SELECT max_bytes FROM storage_budget WHERE id) AS max_bytes FROM recordings r;
ALTER TABLE recordings ADD COLUMN crawl_job_id UUID REFERENCES crawl_jobs(id) ON DELETE SET NULL;
CREATE INDEX recordings_crawl_history ON recordings(crawl_job_id,created_at,id) WHERE crawl_job_id IS NOT NULL;
-- Account for the new column before ordinary UPDATE triggers account for backfill.
UPDATE storage_budget SET used_bytes=used_bytes +
 (SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0) FROM recordings r) -
 (SELECT bytes FROM crawl_provenance_before) WHERE id;
-- Keep schema-only headroom private under the budget lock until commit.
UPDATE storage_budget SET max_bytes=9223372036854775807 WHERE id;
-- Preserve known historical associations without trusting arbitrary snapshot strings as UUIDs.
UPDATE recordings r SET crawl_job_id=j.id FROM crawl_jobs j
 WHERE r.source='crawl' AND j.snapshot->'recording_ids' ? r.id::text;
-- Ordinary writers retain the original cap, even when schema overhead exceeds it.
UPDATE storage_budget SET max_bytes=(SELECT max_bytes FROM crawl_provenance_before) WHERE id;
COMMIT;
