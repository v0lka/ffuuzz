BEGIN;
ALTER TABLE campaigns DROP COLUMN run_tests_start;
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','tests_done','findings_total','execution_stats'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;
COMMIT;
