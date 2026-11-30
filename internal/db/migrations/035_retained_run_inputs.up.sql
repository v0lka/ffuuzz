BEGIN;
-- Retained payloads are private, bounded by the existing SQL quota and removed with their run.
ALTER TABLE campaign_runs ADD COLUMN source_run_id TEXT NOT NULL DEFAULT '';
CREATE TABLE campaign_run_inputs (
 run_id UUID PRIMARY KEY REFERENCES campaign_runs(id) ON DELETE CASCADE,
 version INTEGER NOT NULL CHECK(version=1),
 expires_at TIMESTAMPTZ NOT NULL,
 corpus_sha256 TEXT NOT NULL CHECK(corpus_sha256 ~ '^[a-f0-9]{64}$'),
 plan JSONB NOT NULL CHECK(octet_length(plan::text)<=65536)
);
CREATE INDEX campaign_run_inputs_expiration ON campaign_run_inputs(expires_at,run_id);
CREATE TABLE campaign_run_input_sessions (
 run_id UUID NOT NULL REFERENCES campaign_run_inputs(run_id) ON DELETE CASCADE,
 ordinal INTEGER NOT NULL CHECK(ordinal>=0),
 payload BYTEA NOT NULL CHECK(octet_length(payload)<=1073741824),
 PRIMARY KEY(run_id,ordinal)
);
-- No update path can silently substitute different retained bytes or extend retention.
CREATE FUNCTION ffuuzz_immutable_saved_inputs() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'immutable retained run inputs'; END $$;
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['campaign_run_inputs','campaign_run_input_sessions'] LOOP
  EXECUTE format('CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER immutable_saved_inputs BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION ffuuzz_immutable_saved_inputs()',t);
 END LOOP;
END $$;
CREATE OR REPLACE FUNCTION ffuuzz_immutable_run_inputs() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.source_run_id,NEW.id,NEW.campaign_id,NEW.created_at,NEW.seed,NEW.config_version,NEW.algorithm_version,NEW.config,NEW.recording_ids)
 IS DISTINCT FROM (OLD.source_run_id,OLD.id,OLD.campaign_id,OLD.created_at,OLD.seed,OLD.config_version,OLD.algorithm_version,OLD.config,OLD.recording_ids)
 OR (OLD.corpus_sha256<>'' AND NEW.corpus_sha256<>OLD.corpus_sha256) THEN
  RAISE EXCEPTION 'immutable campaign run inputs';
 END IF;
 RETURN NEW;
END $$;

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
