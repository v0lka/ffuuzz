BEGIN;
-- A retired reservation remains a readable Stop receipt, backed by one retained
-- Start journal row. No independent, unbounded receipt archive is introduced.
ALTER TABLE run_controls ADD COLUMN retired_start_id UUID
 REFERENCES operation_requests(id) ON DELETE CASCADE;
ALTER TABLE run_controls ADD CONSTRAINT retired_start_control CHECK(
 retired_start_id IS NULL OR (kind='http' AND closed AND retired_start_id=run_id));
CREATE INDEX run_controls_retired_start ON run_controls(retired_start_id)
 WHERE retired_start_id IS NOT NULL;

CREATE OR REPLACE FUNCTION ffuuzz_run_control_capacity() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.retired_start_id IS NOT NULL THEN
   RAISE EXCEPTION 'FFUUZZ_CONTROL_RETIRE_CONFLICT' USING ERRCODE='55000';
  END IF;
  UPDATE run_control_budget SET used_rows=used_rows+1 WHERE id AND used_rows<max_rows;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 ELSIF TG_OP='UPDATE' THEN
  IF OLD.retired_start_id IS NOT NULL THEN
   -- Retired identities cannot be reopened or attached to a late actual run.
   IF NEW.retired_start_id IS DISTINCT FROM OLD.retired_start_id OR
    ROW(NEW.id,NEW.kind,NEW.resource_id,NEW.run_id,NEW.created_at) IS DISTINCT FROM
    ROW(OLD.id,OLD.kind,OLD.resource_id,OLD.run_id,OLD.created_at) OR
    EXISTS(SELECT 1 FROM campaign_runs WHERE id=OLD.run_id) THEN
    RAISE EXCEPTION 'FFUUZZ_CONTROL_RETIRE_CONFLICT' USING ERRCODE='55000';
   END IF;
  ELSIF NEW.retired_start_id IS NOT NULL THEN
   IF NOT OLD.closed OR
    ROW(NEW.id,NEW.kind,NEW.resource_id,NEW.run_id,NEW.created_at,NEW.cancel_requested) IS DISTINCT FROM
    ROW(OLD.id,OLD.kind,OLD.resource_id,OLD.run_id,OLD.created_at,OLD.cancel_requested) OR
    EXISTS(SELECT 1 FROM campaign_runs WHERE id=NEW.run_id) OR NOT EXISTS(
     SELECT 1 FROM operation_requests o WHERE o.id=NEW.retired_start_id
      AND o.run_id=NEW.run_id::text AND o.resource_id=NEW.resource_id::text
      AND o.kind IN ('start_campaign','repeat_campaign_run') AND o.status IN ('FAILED','INTERRUPTED')) THEN
    RAISE EXCEPTION 'FFUUZZ_CONTROL_RETIRE_CONFLICT' USING ERRCODE='55000';
   END IF;
   UPDATE run_control_budget SET used_rows=used_rows-1 WHERE id;
  END IF;
 ELSIF TG_OP='DELETE' AND OLD.retired_start_id IS NULL THEN
  UPDATE run_control_budget SET used_rows=used_rows-1 WHERE id;
 END IF;
 RETURN NULL;
END $$;
DROP TRIGGER run_control_capacity ON run_controls;
CREATE TRIGGER run_control_capacity AFTER INSERT OR UPDATE OR DELETE ON run_controls
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_run_control_capacity();
COMMIT;
