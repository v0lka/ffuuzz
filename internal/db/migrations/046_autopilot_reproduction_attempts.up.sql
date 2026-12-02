BEGIN;
-- Task-owned bookkeeping is deliberately outside the manual replay queue. Each
-- record prepays its complete bounded terminal payload at admission.
CREATE TABLE autopilot_reproduction_attempts (
 id UUID PRIMARY KEY,
 task_id UUID NOT NULL REFERENCES autopilot_tasks(id) ON DELETE CASCADE,
 document JSONB NOT NULL CHECK(COALESCE(jsonb_typeof(document)='object'
  AND octet_length(document::text)<=32768
  AND document->>'id'=id::text
  AND document->'owner'->>'task_id'=task_id::text
  AND document->'owner' ?& ARRAY['task_id','plan_version','step_id','delegation_id','action_id','request_key']
  AND document->'source' ?& ARRAY['snapshot_id','snapshot_sha256','evidence_id','finding_id','campaign_id','occurrence_run_id','artifact_id','artifact_run_id','artifact_sha256']
  AND document->>'state' IN ('reserved','running','unknown','completed','failed','cancelled','interrupted')
  AND (document->>'runs')::integer BETWEEN 1 AND 20
  AND jsonb_typeof(document->'owner')='object'
  AND jsonb_typeof(document->'source')='object'
  AND jsonb_typeof(document->'result')='object'
  AND jsonb_typeof(document->'cancel_requested')='boolean'
  AND octet_length((document->'result')::text)<=24576,FALSE)),
 finding_id UUID GENERATED ALWAYS AS ((document->'source'->>'finding_id')::uuid) STORED NOT NULL,
 state TEXT GENERATED ALWAYS AS (document->>'state') STORED NOT NULL,
 storage_reserve TEXT GENERATED ALWAYS AS (repeat(' ',GREATEST(0,32768-octet_length(document::text)))) STORED
);
CREATE UNIQUE INDEX autopilot_attempt_action ON autopilot_reproduction_attempts(task_id, (document->'owner'->>'action_id'));
CREATE UNIQUE INDEX autopilot_attempt_active_finding ON autopilot_reproduction_attempts(finding_id)
 WHERE state IN ('reserved','running','unknown');
CREATE INDEX autopilot_attempt_history ON autopilot_reproduction_attempts(task_id, (document->>'created_at') DESC,id DESC);
CREATE INDEX autopilot_attempt_outstanding ON autopilot_reproduction_attempts(task_id,id)
 WHERE state IN ('reserved','running','unknown');

CREATE FUNCTION ffuuzz_autopilot_attempt_immutable() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id<>OLD.id OR NEW.task_id<>OLD.task_id OR
  (NEW.document - ARRAY['state','claim_id','cancel_requested','result','started_at','finished_at'])
  IS DISTINCT FROM
  (OLD.document - ARRAY['state','claim_id','cancel_requested','result','started_at','finished_at']) THEN
  RAISE EXCEPTION 'immutable autopilot attempt identity' USING ERRCODE='23514';
 END IF;
 IF OLD.document->>'state' IN ('completed','failed','cancelled','interrupted')
  AND NEW.document IS DISTINCT FROM OLD.document THEN
  RAISE EXCEPTION 'immutable terminal autopilot attempt' USING ERRCODE='23514';
 END IF;
 IF COALESCE(OLD.document->>'claim_id','')<>'' AND
  NEW.document->>'claim_id' IS DISTINCT FROM OLD.document->>'claim_id' THEN
  RAISE EXCEPTION 'immutable autopilot attempt claim' USING ERRCODE='23514';
 END IF;
 IF COALESCE(OLD.document->>'claim_id','')='' AND COALESCE(NEW.document->>'claim_id','')<>''
  AND NOT (OLD.document->>'state'='reserved' AND NEW.document->>'state'='running') THEN
  RAISE EXCEPTION 'invalid autopilot attempt claim' USING ERRCODE='23514';
 END IF;
 IF COALESCE(OLD.document->>'started_at','0001-01-01T00:00:00Z')<>'0001-01-01T00:00:00Z' AND
  NEW.document->>'started_at' IS DISTINCT FROM OLD.document->>'started_at' THEN
  RAISE EXCEPTION 'immutable autopilot attempt start' USING ERRCODE='23514';
 END IF;
 IF OLD.document->>'cancel_requested'='true' AND NEW.document->>'cancel_requested'<>'true' THEN
  RAISE EXCEPTION 'immutable autopilot attempt cancellation' USING ERRCODE='23514';
 END IF;
 IF NEW.document->>'state' IS DISTINCT FROM OLD.document->>'state' AND NOT (
  (OLD.document->>'state'='reserved' AND NEW.document->>'state' IN ('running','failed','cancelled','interrupted')) OR
  (OLD.document->>'state'='running' AND NEW.document->>'state' IN ('unknown','completed','failed','cancelled','interrupted')) OR
  (OLD.document->>'state'='unknown' AND NEW.document->>'state' IN ('completed','failed','cancelled','interrupted'))
 ) THEN
  RAISE EXCEPTION 'invalid autopilot attempt transition' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER autopilot_attempt_immutable BEFORE UPDATE ON autopilot_reproduction_attempts
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_autopilot_attempt_immutable();
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON autopilot_reproduction_attempts
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON autopilot_reproduction_attempts
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON autopilot_reproduction_attempts
 REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON autopilot_reproduction_attempts
 REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON autopilot_reproduction_attempts
 REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
