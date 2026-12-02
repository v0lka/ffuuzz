BEGIN;
-- Session control prepays bounded terminal state independently of evidence writes.
CREATE TABLE browser_capture_sessions (
 id UUID PRIMARY KEY,
 config JSONB NOT NULL CHECK(jsonb_typeof(config)='object' AND octet_length(config::text)<=65536),
 created_at TIMESTAMPTZ NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('starting','running','stopping','flushing','completed','failed','interrupted')),
 progress JSONB NOT NULL CHECK(jsonb_typeof(progress)='object' AND octet_length(progress::text)<=4096)
);
CREATE INDEX browser_capture_sessions_page ON browser_capture_sessions(created_at DESC,id DESC);
CREATE FUNCTION ffuuzz_browser_capture_control() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE charge BIGINT; remaining BIGINT;
BEGIN
 IF TG_OP='UPDATE' THEN
  IF NEW.id<>OLD.id OR NEW.config<>OLD.config OR NEW.created_at<>OLD.created_at THEN
   RAISE EXCEPTION 'FFUUZZ_BROWSER_IDENTITY_IMMUTABLE' USING ERRCODE='55000';
  END IF;
  RETURN NEW;
 END IF;
 IF TG_OP='INSERT' THEN
  charge:=octet_length(NEW.config::text)+4608;
  UPDATE control_budget SET used_bytes=used_bytes+charge,used_rows=used_rows+1
   WHERE id AND used_bytes+charge<=max_bytes AND used_rows+1<=max_rows RETURNING used_bytes INTO remaining;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
  RETURN NEW;
 END IF;
 charge:=octet_length(OLD.config::text)+4608;
 UPDATE control_budget SET used_bytes=used_bytes-charge,used_rows=used_rows-1 WHERE id;
 RETURN OLD;
END $$;
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON browser_capture_sessions
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
CREATE TRIGGER browser_capture_identity BEFORE UPDATE ON browser_capture_sessions
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_browser_capture_control();
CREATE TRIGGER browser_capture_control AFTER INSERT OR DELETE ON browser_capture_sessions
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_browser_capture_control();

-- Tombstones preserve membership when a recording is explicitly deleted later.
CREATE TABLE browser_capture_recordings (
 id UUID PRIMARY KEY,
 session_id UUID NOT NULL REFERENCES browser_capture_sessions(id) ON DELETE CASCADE,
 recording_id UUID UNIQUE REFERENCES recordings(id) ON DELETE SET NULL,
 created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX browser_capture_recordings_page ON browser_capture_recordings(session_id,created_at,id);
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON browser_capture_recordings
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON browser_capture_recordings
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON browser_capture_recordings REFERENCING NEW TABLE AS new_rows
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON browser_capture_recordings REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON browser_capture_recordings REFERENCING OLD TABLE AS old_rows
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
