BEGIN;
-- Reconcile only the two affected data tables; the independent control budget is unchanged.
SELECT id FROM storage_budget WHERE id FOR UPDATE;
CREATE TEMP TABLE completion_quota_before ON COMMIT DROP AS
 SELECT COALESCE(SUM(ffuuzz_payload_size(payload)),0)::bigint AS bytes FROM (
  SELECT to_jsonb(r) AS payload FROM crawl_jobs r
  UNION ALL SELECT to_jsonb(r) FROM grpc_objects r
 ) rows;
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','reproduce_attempt_id','reproduce_result','tests_done','run_tests_start','findings_total','execution_stats','traffic_stats','completion_reason'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;

UPDATE storage_budget SET used_bytes=used_bytes + (
 SELECT COALESCE(SUM(ffuuzz_payload_size(payload)),0) FROM (
  SELECT to_jsonb(r) AS payload FROM crawl_jobs r
  UNION ALL SELECT to_jsonb(r) FROM grpc_objects r
 ) rows
) - (SELECT bytes FROM completion_quota_before) WHERE id;
COMMIT;
