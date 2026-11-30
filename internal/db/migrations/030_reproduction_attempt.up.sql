BEGIN;
-- Fixed-size operational metadata permits completion even at the storage limit.
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','reproduce_attempt_id','reproduce_result','tests_done','run_tests_start','findings_total','execution_stats'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;
ALTER TABLE findings ADD COLUMN reproduce_attempt_id UUID;
ALTER TABLE findings ADD COLUMN reproduce_result JSONB;
ALTER TABLE findings ADD CONSTRAINT reproduce_result_size CHECK(reproduce_result IS NULL OR octet_length(reproduce_result::text)<=32768);
UPDATE findings SET reproduce_attempt_id=gen_random_uuid() WHERE reproduce_status IS NOT NULL;

-- Reconcile logical bytes after columns and operational exclusions change.
DO $$ DECLARE t RECORD; b BIGINT; n BIGINT; total_b BIGINT:=0; total_n BIGINT:=0; BEGIN
 FOR t IN SELECT c.oid::regclass AS name FROM pg_class c JOIN pg_namespace ns ON ns.oid=c.relnamespace
 WHERE ns.nspname=current_schema() AND NOT c.relispartition
 AND EXISTS(SELECT 1 FROM pg_trigger tr WHERE tr.tgrelid=c.oid AND tr.tgname='storage_budget_insert') LOOP
  EXECUTE format('SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) FROM %s r',t.name) INTO b,n;
  total_b:=total_b+b;total_n:=total_n+n;
 END LOOP;
 UPDATE storage_budget SET used_bytes=total_b,used_rows=total_n WHERE id;
END $$;
COMMIT;
