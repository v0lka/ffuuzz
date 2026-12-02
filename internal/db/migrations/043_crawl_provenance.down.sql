BEGIN;
SELECT id FROM storage_budget WHERE id FOR UPDATE;
CREATE TEMP TABLE crawl_provenance_before ON COMMIT DROP AS
 SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0)::bigint AS bytes FROM recordings r;
ALTER TABLE recordings DROP COLUMN crawl_job_id;
UPDATE storage_budget SET used_bytes=used_bytes +
 (SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0) FROM recordings r) -
 (SELECT bytes FROM crawl_provenance_before) WHERE id;
COMMIT;
