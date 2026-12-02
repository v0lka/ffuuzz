BEGIN;
-- Restoring the old accounting must fit the old quota without raising its limit.
DO $$ BEGIN
 UPDATE run_control_budget SET used_rows=(SELECT COUNT(*) FROM run_controls)
  WHERE id AND max_rows>=(SELECT COUNT(*) FROM run_controls);
 IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
END $$;
DROP TRIGGER run_control_capacity ON run_controls;
ALTER TABLE run_controls DROP COLUMN retired_start_id;
CREATE OR REPLACE FUNCTION ffuuzz_run_control_capacity() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  UPDATE run_control_budget SET used_rows=used_rows+1 WHERE id AND used_rows<max_rows;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 ELSIF TG_OP='DELETE' THEN
  UPDATE run_control_budget SET used_rows=used_rows-1 WHERE id;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER run_control_capacity AFTER INSERT OR DELETE ON run_controls
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_run_control_capacity();
COMMIT;
