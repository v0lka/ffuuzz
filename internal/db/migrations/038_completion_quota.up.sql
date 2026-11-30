BEGIN;
-- Reconcile only the two affected data tables; the independent control budget is unchanged.
SELECT id FROM storage_budget WHERE id FOR UPDATE;
CREATE TEMP TABLE completion_quota_before ON COMMIT DROP AS
 SELECT COALESCE(SUM(ffuuzz_payload_size(payload)),0)::bigint AS bytes FROM (
  SELECT to_jsonb(r) AS payload FROM crawl_jobs r
  UNION ALL SELECT to_jsonb(r) FROM grpc_objects r
 ) rows;
-- Operational progress must remain writable after retained evidence fills its quota.
-- Only typed bookkeeping is excluded; unknown fields and replay payloads still count.
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 WITH projected AS (
 SELECT CASE
  WHEN value ? 'snapshot' AND value ? 'status' AND jsonb_typeof(value->'snapshot')='object'
   THEN jsonb_set(value, '{snapshot}', (value->'snapshot') - ARRAY[
    'status','updated_at','completed_at','stats','recording_ids','partial','messages'])
  WHEN value->>'kind'='finding' AND jsonb_typeof(value->'data')='object'
   THEN jsonb_set(value, '{data}', (value->'data') - ARRAY[
    'reproduced','reproduction_stats','reproduction_calls'])
  ELSE value END AS payload
 )
 SELECT octet_length((payload - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','reproduce_attempt_id','reproduce_result','tests_done','run_tests_start','findings_total','execution_stats','traffic_stats','completion_reason'] - CASE WHEN payload ? 'job_id' AND payload ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN payload ? 'key_hash' AND payload ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint FROM projected
$$;

UPDATE storage_budget SET used_bytes=used_bytes + (
 SELECT COALESCE(SUM(ffuuzz_payload_size(payload)),0) FROM (
  SELECT to_jsonb(r) AS payload FROM crawl_jobs r
  UNION ALL SELECT to_jsonb(r) FROM grpc_objects r
 ) rows
) - (SELECT bytes FROM completion_quota_before) WHERE id;
COMMIT;
