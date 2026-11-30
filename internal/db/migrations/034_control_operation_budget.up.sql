BEGIN;
-- Reserve control-journal capacity independently of retained HTTP evidence.
ALTER TABLE storage_budget ADD COLUMN control_bytes BIGINT NOT NULL DEFAULT 0 CHECK(control_bytes>=0);
ALTER TABLE storage_budget ADD COLUMN control_rows BIGINT NOT NULL DEFAULT 0 CHECK(control_rows>=0);
ALTER TABLE storage_budget ADD COLUMN max_control_bytes BIGINT NOT NULL DEFAULT 67108864 CHECK(max_control_bytes>0);
ALTER TABLE storage_budget ADD COLUMN max_control_rows BIGINT NOT NULL DEFAULT 100000 CHECK(max_control_rows>0);
UPDATE storage_budget SET
 control_bytes=(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(o))),0) FROM operation_requests o WHERE kind IN ('stop_campaign','stop_crawl','stop_grpc_campaign')),
 control_rows=(SELECT COUNT(*) FROM operation_requests WHERE kind IN ('stop_campaign','stop_crawl','stop_grpc_campaign'))
 WHERE id;
UPDATE storage_budget SET used_bytes=used_bytes-control_bytes,used_rows=used_rows-control_rows WHERE id;

-- The journal remains unique across action kinds, with indefinitely retained keys.
CREATE OR REPLACE FUNCTION ffuuzz_storage_guard_statement() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
 bytes_delta BIGINT:=0; rows_delta BIGINT:=0; old_bytes BIGINT:=0; old_count BIGINT:=0;
 control_bytes_delta BIGINT:=0; control_rows_delta BIGINT:=0;
 old_control_bytes BIGINT:=0; old_control_rows BIGINT:=0; remaining BIGINT;
BEGIN
 IF TG_OP<>'DELETE' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO bytes_delta,rows_delta
   FROM new_rows r WHERE TG_TABLE_NAME<>'operation_requests' OR to_jsonb(r)->>'kind' NOT IN ('stop_campaign','stop_crawl','stop_grpc_campaign');
  IF TG_TABLE_NAME='operation_requests' THEN
   SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO control_bytes_delta,control_rows_delta
    FROM new_rows r WHERE to_jsonb(r)->>'kind' IN ('stop_campaign','stop_crawl','stop_grpc_campaign');
  END IF;
 END IF;
 IF TG_OP<>'INSERT' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO old_bytes,old_count
   FROM old_rows r WHERE TG_TABLE_NAME<>'operation_requests' OR to_jsonb(r)->>'kind' NOT IN ('stop_campaign','stop_crawl','stop_grpc_campaign');
  IF TG_TABLE_NAME='operation_requests' THEN
   SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO old_control_bytes,old_control_rows
    FROM old_rows r WHERE to_jsonb(r)->>'kind' IN ('stop_campaign','stop_crawl','stop_grpc_campaign');
  END IF;
 END IF;
 bytes_delta:=bytes_delta-old_bytes; rows_delta:=rows_delta-old_count;
 control_bytes_delta:=control_bytes_delta-old_control_bytes; control_rows_delta:=control_rows_delta-old_control_rows;
 IF bytes_delta=0 AND rows_delta=0 AND control_bytes_delta=0 AND control_rows_delta=0 THEN RETURN NULL; END IF;
 UPDATE storage_budget SET used_bytes=used_bytes+bytes_delta,used_rows=used_rows+rows_delta,
  control_bytes=control_bytes+control_bytes_delta,control_rows=control_rows+control_rows_delta
 WHERE id AND (bytes_delta<=0 OR used_bytes+bytes_delta<=max_bytes)
  AND (rows_delta<=0 OR used_rows+rows_delta<=max_rows)
  AND (control_bytes_delta<=0 OR control_bytes+control_bytes_delta<=max_control_bytes)
  AND (control_rows_delta<=0 OR control_rows+control_rows_delta<=max_control_rows)
 RETURNING used_bytes INTO remaining;
 IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 RETURN NULL;
END $$;
COMMIT;
