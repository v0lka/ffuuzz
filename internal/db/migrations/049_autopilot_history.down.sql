BEGIN;
-- Freezing is explicitly irreversible: rollback must not silently restore writes or reserves.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM autopilot_tasks WHERE document->>'history_frozen'='true') THEN
  RAISE EXCEPTION 'FFUUZZ_TASK_HISTORY_FROZEN' USING ERRCODE='55000';
 END IF;
END $$;
DROP TRIGGER autopilot_history_immutable ON autopilot_tasks;
DROP FUNCTION ffuuzz_autopilot_history_immutable();
ALTER TABLE autopilot_tasks DROP COLUMN storage_reserve;
ALTER TABLE autopilot_tasks ADD COLUMN storage_reserve TEXT GENERATED ALWAYS AS (
 repeat(' ',GREATEST(0,2097152-octet_length(document::text)))) STORED;
COMMIT;
