BEGIN;
DELETE FROM analysis_job_items;
DELETE FROM analysis_jobs;
DROP TABLE analysis_job_items;
DROP TABLE analysis_jobs;
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','tests_done','findings_total','execution_stats'])::text)::bigint
$$;
COMMIT;
