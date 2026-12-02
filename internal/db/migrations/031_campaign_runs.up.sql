BEGIN;
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','reproduce_attempt_id','reproduce_result','tests_done','run_tests_start','findings_total','execution_stats','traffic_stats','completion_reason'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;

-- Historical executions are append-only identities; old campaigns retain their legacy totals.
CREATE TABLE campaign_runs (
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 status TEXT NOT NULL CHECK(status IN ('STARTING','RUNNING','STOPPING','STOPPED','FINISHED','FAILED')),
 created_at TIMESTAMPTZ NOT NULL,
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 seed BIGINT NOT NULL CHECK(seed>=0),
 config_version INTEGER NOT NULL CHECK(config_version>0),
 algorithm_version TEXT NOT NULL,
 config JSONB NOT NULL,
 recording_ids JSONB NOT NULL,
 corpus_sha256 TEXT NOT NULL DEFAULT '',
 tests_done INTEGER NOT NULL DEFAULT 0,
 findings_total INTEGER NOT NULL DEFAULT 0,
 execution_stats JSONB NOT NULL DEFAULT '{}',
 completion_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX campaign_runs_page ON campaign_runs(campaign_id,created_at DESC,id DESC);
ALTER TABLE campaigns ADD COLUMN active_run_id UUID REFERENCES campaign_runs(id) ON DELETE SET NULL;
ALTER TABLE campaigns ADD COLUMN traffic_stats JSONB NOT NULL DEFAULT '{}';
-- Preserve legacy shared pacing and traffic counters while discarding run-only graphs.
UPDATE campaigns SET traffic_stats=execution_stats - ARRAY[
 'visualization','ml','corpus','state_exploration','artifacts',
 'tasks_generated','tasks_attempted','tasks_completed','tasks_failed','tasks_skipped',
 'mutation_attempts','mutations_applied','mutations_skipped','mutation_errors'];
ALTER TABLE findings ADD COLUMN run_id UUID REFERENCES campaign_runs(id) ON DELETE SET NULL;
CREATE INDEX findings_run ON findings(run_id) WHERE run_id IS NOT NULL;
-- Partitionable findings cannot be referenced by a foreign key on id alone.
CREATE TABLE finding_occurrences (
 run_id UUID NOT NULL REFERENCES campaign_runs(id) ON DELETE CASCADE,
 finding_id UUID NOT NULL,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(run_id,finding_id)
);
CREATE INDEX finding_occurrences_history ON finding_occurrences(finding_id,first_seen_at DESC);
-- All writers retain strict quota and owner fencing, including new history tables.
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['campaign_runs','finding_occurrences'] LOOP
  EXECUTE format('CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
-- Execution identity and inputs cannot be rewritten by later campaign edits.
CREATE FUNCTION ffuuzz_immutable_run_inputs() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.id,NEW.campaign_id,NEW.created_at,NEW.seed,NEW.config_version,NEW.algorithm_version,NEW.config,NEW.recording_ids)
 IS DISTINCT FROM (OLD.id,OLD.campaign_id,OLD.created_at,OLD.seed,OLD.config_version,OLD.algorithm_version,OLD.config,OLD.recording_ids)
 OR (OLD.corpus_sha256<>'' AND NEW.corpus_sha256<>OLD.corpus_sha256) THEN
  RAISE EXCEPTION 'immutable campaign run inputs';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER immutable_run_inputs BEFORE UPDATE ON campaign_runs
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_immutable_run_inputs();
-- Lifecycle changes and legacy additive counters update the current run atomically.
CREATE FUNCTION ffuuzz_campaign_run_projection() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.active_run_id IS NOT NULL THEN
  UPDATE campaign_runs SET status=NEW.status, started_at=NEW.started_at,
   finished_at=NEW.finished_at,
   tests_done=tests_done + (NEW.tests_done-OLD.tests_done),
   findings_total=findings_total + (NEW.findings_total-OLD.findings_total)
  WHERE id=NEW.active_run_id AND campaign_id=NEW.id;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER campaign_run_projection AFTER UPDATE OF status,tests_done,findings_total ON campaigns
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_campaign_run_projection();
-- Derive run identity inside the insertion transaction, including batched publication.
CREATE FUNCTION ffuuzz_finding_run_identity() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.run_id IS NULL THEN
  SELECT active_run_id INTO NEW.run_id FROM campaigns WHERE id=NEW.campaign_id AND status IN ('RUNNING','STOPPING');
 END IF;
 IF NEW.run_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM campaign_runs WHERE id=NEW.run_id AND campaign_id=NEW.campaign_id) THEN
  RAISE EXCEPTION 'finding run does not belong to campaign';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER finding_run_identity BEFORE INSERT ON findings
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_finding_run_identity();
-- Insert observations in the same transaction as initial finding publication.
CREATE FUNCTION ffuuzz_finding_run_observation() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.run_id IS NOT NULL THEN
  INSERT INTO finding_occurrences(run_id,finding_id,campaign_id)
   VALUES(NEW.run_id,NEW.id,NEW.campaign_id) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER finding_run_observation AFTER INSERT ON findings
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_finding_run_observation();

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
