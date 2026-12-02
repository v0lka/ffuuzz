BEGIN;
DROP TRIGGER start_control_sync ON operation_requests;
DROP FUNCTION ffuuzz_sync_start_control();
DELETE FROM run_controls WHERE kind='http' AND run_id IN (SELECT run_id::uuid FROM operation_requests WHERE run_id<>'') AND NOT EXISTS(SELECT 1 FROM campaign_runs WHERE campaign_runs.id=run_controls.run_id);
UPDATE storage_budget SET used_bytes=used_bytes-(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))-ffuuzz_payload_size(to_jsonb(r)-'run_id')),0) FROM operation_requests r WHERE kind NOT IN ('stop_campaign','stop_crawl','stop_grpc_campaign')) WHERE id;
UPDATE control_budget SET used_bytes=used_bytes-(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))-ffuuzz_payload_size(to_jsonb(r)-'run_id')),0) FROM operation_requests r WHERE kind IN ('stop_campaign','stop_crawl','stop_grpc_campaign')) WHERE id;
ALTER TABLE operation_requests DROP COLUMN run_id;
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
   VALUES(gen_random_uuid(),k,resource,rid,terminal,born);
 ELSIF terminal THEN
  UPDATE run_controls SET closed=TRUE WHERE kind=k AND run_id=rid AND NOT closed;
 END IF;
 RETURN NULL;
END $$;
COMMIT;
