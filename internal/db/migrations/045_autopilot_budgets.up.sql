BEGIN;
-- Budget admissions are separate from the bounded task-command journal. Each
-- row prepays its complete mutable payload so settlement never needs capacity.
CREATE TABLE autopilot_budget_state (
 task_id UUID PRIMARY KEY REFERENCES autopilot_tasks(id) ON DELETE CASCADE,
 document JSONB NOT NULL CHECK(jsonb_typeof(document)='object' AND octet_length(document::text)<=1024
  AND COALESCE((document->>'target_attempts')::bigint,-1)>=0
  AND COALESCE((document->>'model_calls')::bigint,-1)>=0
  AND COALESCE((document->>'input_tokens')::bigint,-1)>=0
  AND COALESCE((document->>'output_tokens')::bigint,-1)>=0
  AND COALESCE((document->>'pre_start_calls')::bigint,-1)>=0
  AND COALESCE((document->>'estimated_permits')::bigint,-1)>=0),
 storage_reserve TEXT GENERATED ALWAYS AS (repeat(' ',GREATEST(0,1024-octet_length(document::text)))) STORED
);
CREATE TABLE autopilot_budget_permits (
 id UUID PRIMARY KEY,
 task_id UUID NOT NULL REFERENCES autopilot_tasks(id) ON DELETE CASCADE,
 document JSONB NOT NULL CHECK(jsonb_typeof(document)='object' AND octet_length(document::text)<=2048
  AND document->'permit'->>'ID'=id::text AND document->'permit'->>'TaskID'=task_id::text
  AND document->'permit'->>'Status' IN ('reserved','settled','unknown')),
 storage_reserve TEXT GENERATED ALWAYS AS (repeat(' ',GREATEST(0,2048-octet_length(document::text)))) STORED
);
CREATE INDEX autopilot_budget_permit_task ON autopilot_budget_permits(task_id,id);
-- Completed permits retain idempotency identities without making every send
-- scan the entire history when observing outstanding work or finalizing.
CREATE INDEX autopilot_budget_permit_outstanding ON autopilot_budget_permits(task_id)
 WHERE document->'permit'->>'Status' IN ('reserved','unknown');
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['autopilot_budget_state','autopilot_budget_permits'] LOOP
  EXECUTE format('CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
COMMIT;
