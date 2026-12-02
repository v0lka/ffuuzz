BEGIN;
-- Starts reserve a bounded control slot; stopping only updates a pre-existing boolean.
CREATE TABLE run_control_budget (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 used_rows BIGINT NOT NULL DEFAULT 0 CHECK(used_rows>=0),
 max_rows BIGINT NOT NULL DEFAULT 100000 CHECK(max_rows>0)
);
INSERT INTO run_control_budget(id) VALUES(TRUE);
CREATE TABLE run_controls (
 id UUID PRIMARY KEY,
 kind TEXT NOT NULL CHECK(kind IN ('http','grpc','crawl')),
 resource_id UUID NOT NULL,
 run_id UUID NOT NULL,
 cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
 closed BOOLEAN NOT NULL DEFAULT FALSE,
 created_at TIMESTAMPTZ NOT NULL,
 UNIQUE(kind,run_id)
);
CREATE INDEX run_controls_pending ON run_controls(created_at,id) WHERE cancel_requested AND NOT closed;
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON run_controls
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON run_control_budget
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();

-- Inserts follow data locks; cancellation never acquires either quota row.
CREATE FUNCTION ffuuzz_run_control_capacity() RETURNS TRIGGER LANGUAGE plpgsql AS $$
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

-- The start and its stop reservation commit together, including uncertain acknowledgements.
CREATE FUNCTION ffuuzz_sync_run_control() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE k TEXT; rid UUID; resource UUID; terminal BOOLEAN; born TIMESTAMPTZ;
BEGIN
 IF TG_TABLE_NAME='grpc_objects' AND (CASE WHEN TG_OP='DELETE' THEN to_jsonb(OLD)->>'kind' ELSE to_jsonb(NEW)->>'kind' END)<>'campaign' THEN
  RETURN NULL;
 END IF;
 IF TG_OP='DELETE' THEN
  k:=CASE TG_TABLE_NAME WHEN 'campaign_runs' THEN 'http' WHEN 'grpc_objects' THEN 'grpc' ELSE 'crawl' END;
  DELETE FROM run_controls WHERE kind=k AND run_id=OLD.id;
  RETURN NULL;
 END IF;
 rid:=NEW.id; born:=NEW.created_at;
 k:=CASE TG_TABLE_NAME WHEN 'campaign_runs' THEN 'http' WHEN 'grpc_objects' THEN 'grpc' ELSE 'crawl' END;
 resource:=CASE WHEN TG_TABLE_NAME='campaign_runs' THEN (to_jsonb(NEW)->>'campaign_id')::uuid ELSE NEW.id END;
 terminal:=NEW.status NOT IN ('STARTING','QUEUED','RUNNING','STOPPING');
 IF TG_OP='INSERT' THEN
  INSERT INTO run_controls(id,kind,resource_id,run_id,closed,created_at)
   VALUES(gen_random_uuid(),k,resource,rid,terminal,born);
 ELSIF terminal THEN
  UPDATE run_controls SET closed=TRUE WHERE kind=k AND run_id=rid AND NOT closed;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER run_control_sync AFTER INSERT OR UPDATE OR DELETE ON campaign_runs FOR EACH ROW EXECUTE FUNCTION ffuuzz_sync_run_control();
CREATE TRIGGER run_control_sync AFTER INSERT OR UPDATE OR DELETE ON grpc_objects FOR EACH ROW EXECUTE FUNCTION ffuuzz_sync_run_control();
CREATE TRIGGER run_control_sync AFTER INSERT OR UPDATE OR DELETE ON crawl_jobs FOR EACH ROW EXECUTE FUNCTION ffuuzz_sync_run_control();
UPDATE run_control_budget SET max_rows=GREATEST(max_rows,
 (SELECT count(*) FROM campaign_runs)+(SELECT count(*) FROM grpc_objects WHERE kind='campaign')+(SELECT count(*) FROM crawl_jobs));
-- Existing retained runs receive reservations too; historical runs are already closed.
INSERT INTO run_controls(id,kind,resource_id,run_id,closed,created_at)
 SELECT gen_random_uuid(),'http',campaign_id,id,status NOT IN ('STARTING','RUNNING','STOPPING'),created_at FROM campaign_runs
 UNION ALL SELECT gen_random_uuid(),'grpc',id,id,status<>'RUNNING',created_at FROM grpc_objects WHERE kind='campaign'
 UNION ALL SELECT gen_random_uuid(),'crawl',id,id,status NOT IN ('QUEUED','RUNNING','STOPPING'),created_at FROM crawl_jobs;
COMMIT;
