BEGIN;
DROP TRIGGER finding_run_identity ON findings;
DROP FUNCTION ffuuzz_finding_run_identity();
DROP TRIGGER finding_run_observation ON findings;
DROP FUNCTION ffuuzz_finding_run_observation();
DROP TRIGGER campaign_run_projection ON campaigns;
DROP FUNCTION ffuuzz_campaign_run_projection();
ALTER TABLE findings DROP COLUMN run_id;
ALTER TABLE campaigns DROP COLUMN active_run_id;
ALTER TABLE campaigns DROP COLUMN traffic_stats;
DROP TABLE finding_occurrences;
DROP TABLE campaign_runs;
DROP FUNCTION ffuuzz_immutable_run_inputs();
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','reproduce_attempt_id','reproduce_result','tests_done','run_tests_start','findings_total','execution_stats'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;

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
