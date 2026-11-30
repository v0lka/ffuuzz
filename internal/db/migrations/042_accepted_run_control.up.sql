BEGIN;
-- The accepted receipt reserves cancellation before the engine can touch data stores.
ALTER TABLE operation_requests ADD COLUMN run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE operation_requests ADD CONSTRAINT operation_run_identity CHECK(
 run_id='' OR (kind IN ('start_campaign','repeat_campaign_run') AND run_id=id::text AND resource_id<>''));
CREATE FUNCTION ffuuzz_sync_start_control() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  IF OLD.run_id<>'' AND NOT EXISTS(SELECT 1 FROM campaign_runs WHERE id=OLD.run_id::uuid) THEN
   DELETE FROM run_controls WHERE kind='http' AND run_id=OLD.run_id::uuid;
  END IF;
  RETURN NULL;
 END IF;
 IF TG_OP='UPDATE' AND (NEW.run_id IS DISTINCT FROM OLD.run_id OR (OLD.run_id<>'' AND NEW.resource_id IS DISTINCT FROM OLD.resource_id)) THEN
  RAISE EXCEPTION 'immutable operation run identity';
 END IF;
 IF NEW.run_id='' THEN RETURN NULL; END IF;
 IF TG_OP='INSERT' THEN
  INSERT INTO run_controls(id,kind,resource_id,run_id,created_at)
   VALUES(gen_random_uuid(),'http',NEW.resource_id::uuid,NEW.run_id::uuid,NEW.created_at);
 ELSIF NEW.status NOT IN ('QUEUED','RUNNING') AND NOT EXISTS(
  SELECT 1 FROM campaign_runs WHERE id=NEW.run_id::uuid AND status IN ('STARTING','RUNNING','STOPPING')) THEN
  UPDATE run_controls SET closed=TRUE WHERE kind='http' AND run_id=NEW.run_id::uuid AND NOT closed;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER start_control_sync AFTER INSERT OR UPDATE OR DELETE ON operation_requests
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_sync_start_control();

-- Creating the actual run consumes its existing reservation without clearing Stop.
CREATE OR REPLACE FUNCTION ffuuzz_sync_run_control() RETURNS TRIGGER LANGUAGE plpgsql AS $$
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
   VALUES(gen_random_uuid(),k,resource,rid,terminal,born)
   ON CONFLICT(kind,run_id) DO UPDATE SET closed=run_controls.closed OR EXCLUDED.closed;
 ELSIF terminal THEN
  UPDATE run_controls SET closed=TRUE WHERE kind=k AND run_id=rid AND NOT closed;
 END IF;
 RETURN NULL;
END $$;

-- Account for the new immutable field in both independent journal budgets.
UPDATE storage_budget SET used_bytes=used_bytes+(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))-ffuuzz_payload_size(to_jsonb(r)-'run_id')),0) FROM operation_requests r WHERE kind NOT IN ('stop_campaign','stop_crawl','stop_grpc_campaign')) WHERE id;
UPDATE control_budget SET used_bytes=used_bytes+(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))-ffuuzz_payload_size(to_jsonb(r)-'run_id')),0) FROM operation_requests r WHERE kind IN ('stop_campaign','stop_crawl','stop_grpc_campaign')) WHERE id;
COMMIT;
