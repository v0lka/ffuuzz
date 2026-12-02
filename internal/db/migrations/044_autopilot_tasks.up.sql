BEGIN;
-- Each aggregate reserves its complete logical capacity at admission. Future
-- receipts, results and terminal bookkeeping cannot grow retained-data usage.
CREATE TABLE autopilot_tasks (
 id UUID PRIMARY KEY,
 create_key TEXT NOT NULL UNIQUE CHECK(octet_length(create_key) BETWEEN 1 AND 128),
 document JSONB NOT NULL CHECK(jsonb_typeof(document)='object'
  AND document->'task'->>'id'=id::text
  AND (document->'task'->>'revision')::bigint>0
  AND document->'task'->>'state' IN ('planning','ready','running','waiting_user','stopping','completed','partial','failed','cancelled','interrupted')
  AND octet_length(document::text)<=2097152),
 storage_reserve TEXT GENERATED ALWAYS AS (repeat(' ',GREATEST(0,2097152-octet_length(document::text)))) STORED
);
CREATE INDEX autopilot_task_history ON autopilot_tasks ((document->'task'->>'created_at') DESC,id DESC);
CREATE INDEX autopilot_task_recovery ON autopilot_tasks ((document->'task'->>'epoch'),id);

-- A control row is prepaid with its task. Stop changes only fixed booleans:
-- neither a retained-data lock nor capacity for another journal row is needed.
CREATE TABLE autopilot_control_budget (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 used_rows BIGINT NOT NULL DEFAULT 0 CHECK(used_rows>=0),
 max_rows BIGINT NOT NULL DEFAULT 10000 CHECK(max_rows>0)
);
INSERT INTO autopilot_control_budget(id) VALUES(TRUE);
CREATE TABLE autopilot_task_controls (
 task_id UUID PRIMARY KEY REFERENCES autopilot_tasks(id) ON DELETE CASCADE,
 cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
 closed BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE FUNCTION ffuuzz_autopilot_control_capacity() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  UPDATE autopilot_control_budget SET used_rows=used_rows+1 WHERE id AND used_rows<max_rows;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 ELSE
  UPDATE autopilot_control_budget SET used_rows=used_rows-1 WHERE id;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER autopilot_control_capacity AFTER INSERT OR DELETE ON autopilot_task_controls
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_autopilot_control_capacity();

CREATE TABLE autopilot_snapshots (
 id UUID PRIMARY KEY,
 task_id UUID NOT NULL REFERENCES autopilot_tasks(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(octet_length(kind) BETWEEN 1 AND 64),
 sha256 TEXT NOT NULL CHECK(sha256 ~ '^[0-9a-f]{64}$'),
 content BYTEA NOT NULL CHECK(octet_length(content)<=4194304),
 expires_at TIMESTAMPTZ NOT NULL,
 available BOOLEAN NOT NULL DEFAULT TRUE,
 CHECK(available OR octet_length(content)=0)
);
CREATE INDEX autopilot_snapshot_expiration ON autopilot_snapshots(expires_at,id) WHERE available;
CREATE INDEX autopilot_snapshot_task ON autopilot_snapshots(task_id,id);
-- The sole update is expiry into an identity/digest tombstone. Inputs never
-- change, extend retention, or become available again under their former ID.
CREATE FUNCTION ffuuzz_autopilot_snapshot_immutable() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.id,NEW.task_id,NEW.kind,NEW.sha256,NEW.expires_at)
  IS DISTINCT FROM (OLD.id,OLD.task_id,OLD.kind,OLD.sha256,OLD.expires_at)
  OR NOT OLD.available OR NEW.available OR octet_length(NEW.content)<>0 THEN
  RAISE EXCEPTION 'immutable autopilot snapshot';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER autopilot_snapshot_immutable BEFORE UPDATE ON autopilot_snapshots
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_autopilot_snapshot_immutable();

DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['autopilot_tasks','autopilot_task_controls','autopilot_control_budget','autopilot_snapshots'] LOOP
  EXECUTE format('CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()',t);
 END LOOP;
 FOREACH t IN ARRAY ARRAY['autopilot_tasks','autopilot_snapshots'] LOOP
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
COMMIT;
