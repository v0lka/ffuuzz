BEGIN;
-- Existing rows retain exactly the same prepaid accounting until explicitly frozen.
ALTER TABLE autopilot_tasks DROP COLUMN storage_reserve;
ALTER TABLE autopilot_tasks ADD COLUMN storage_reserve TEXT GENERATED ALWAYS AS (
 CASE WHEN document->>'history_frozen'='true' THEN ''
 ELSE repeat(' ',GREATEST(0,2097152-octet_length(document::text))) END) STORED;

-- Frozen history retains receipts and report bytes but cannot consume new document space.
CREATE FUNCTION ffuuzz_autopilot_history_immutable() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' AND NEW.document ? 'history_frozen' THEN
  RAISE EXCEPTION 'FFUUZZ_TASK_HISTORY_FROZEN' USING ERRCODE='55000';
 END IF;
 IF TG_OP='UPDATE' AND OLD.document->>'history_frozen'='true' AND NEW.document IS DISTINCT FROM OLD.document THEN
  RAISE EXCEPTION 'FFUUZZ_TASK_HISTORY_FROZEN' USING ERRCODE='55000';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER autopilot_history_immutable BEFORE INSERT OR UPDATE OF document ON autopilot_tasks
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_autopilot_history_immutable();
COMMIT;
