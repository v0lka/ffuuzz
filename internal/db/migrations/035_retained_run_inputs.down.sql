BEGIN;
DELETE FROM campaign_run_inputs;
DROP TABLE campaign_run_input_sessions;
DROP TABLE campaign_run_inputs;
DROP FUNCTION ffuuzz_immutable_saved_inputs();
CREATE OR REPLACE FUNCTION ffuuzz_immutable_run_inputs() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.id,NEW.campaign_id,NEW.created_at,NEW.seed,NEW.config_version,NEW.algorithm_version,NEW.config,NEW.recording_ids)
 IS DISTINCT FROM (OLD.id,OLD.campaign_id,OLD.created_at,OLD.seed,OLD.config_version,OLD.algorithm_version,OLD.config,OLD.recording_ids)
 OR (OLD.corpus_sha256<>'' AND NEW.corpus_sha256<>OLD.corpus_sha256) THEN
  RAISE EXCEPTION 'immutable campaign run inputs';
 END IF;
 RETURN NEW;
END $$;
ALTER TABLE campaign_runs DROP COLUMN source_run_id;

-- Reconcile logical sizes after the run schema changes, preserving separate control capacity.
DO $$ DECLARE t RECORD; b BIGINT; n BIGINT; total_b BIGINT:=0; total_n BIGINT:=0; BEGIN
 FOR t IN SELECT c.oid::regclass AS name,c.relname FROM pg_class c JOIN pg_namespace ns ON ns.oid=c.relnamespace
 WHERE ns.nspname=current_schema() AND NOT c.relispartition
 AND EXISTS(SELECT 1 FROM pg_trigger tr WHERE tr.tgrelid=c.oid AND tr.tgname='storage_budget_insert') LOOP
  IF t.relname='operation_requests' THEN
   EXECUTE format('SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) FROM %s r WHERE kind NOT IN (''stop_campaign'',''stop_crawl'',''stop_grpc_campaign'')',t.name) INTO b,n;
  ELSE
   EXECUTE format('SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) FROM %s r',t.name) INTO b,n;
  END IF;
  total_b:=total_b+b;total_n:=total_n+n;
 END LOOP;
 UPDATE storage_budget SET used_bytes=total_b,used_rows=total_n WHERE id;
END $$;
COMMIT;
