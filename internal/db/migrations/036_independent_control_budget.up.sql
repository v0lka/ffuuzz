BEGIN;
-- Cancellation receipts must not wait for a transaction reserving evidence capacity.
CREATE TABLE control_budget (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 used_bytes BIGINT NOT NULL DEFAULT 0 CHECK(used_bytes>=0),
 used_rows BIGINT NOT NULL DEFAULT 0 CHECK(used_rows>=0),
 max_bytes BIGINT NOT NULL DEFAULT 67108864 CHECK(max_bytes>0),
 max_rows BIGINT NOT NULL DEFAULT 100000 CHECK(max_rows>0)
);
INSERT INTO control_budget(id,used_bytes,used_rows,max_bytes,max_rows)
 SELECT id,control_bytes,control_rows,max_control_bytes,max_control_rows FROM storage_budget;
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON control_budget
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
ALTER TABLE storage_budget DROP COLUMN control_bytes, DROP COLUMN control_rows,
 DROP COLUMN max_control_bytes, DROP COLUMN max_control_rows;

-- Mixed maintenance statements retain canonical data-then-control lock ordering.
-- Only the journal's bounded control-only transaction may take the independent lane.
CREATE OR REPLACE FUNCTION ffuuzz_storage_lock() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='operation_requests' AND current_setting('ffuuzz.control_operation',TRUE)='on' THEN
  PERFORM id FROM control_budget WHERE id FOR UPDATE;
 ELSE
  PERFORM id FROM storage_budget WHERE id FOR UPDATE;
  IF TG_TABLE_NAME='operation_requests' THEN
   PERFORM id FROM control_budget WHERE id FOR UPDATE;
  END IF;
 END IF;
 RETURN NULL;
END $$;

-- Each retained row still consumes exactly one budget; control mode cannot admit data.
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
 -- Check row membership before subtracting: even a zero-delta data UPDATE is forbidden.
 IF TG_TABLE_NAME='operation_requests' AND current_setting('ffuuzz.control_operation',TRUE)='on'
  AND (rows_delta<>0 OR old_count<>0) THEN
  RAISE EXCEPTION 'FFUUZZ_CONTROL_ONLY' USING ERRCODE='55000';
 END IF;
 bytes_delta:=bytes_delta-old_bytes; rows_delta:=rows_delta-old_count;
 control_bytes_delta:=control_bytes_delta-old_control_bytes; control_rows_delta:=control_rows_delta-old_control_rows;
 IF bytes_delta<>0 OR rows_delta<>0 THEN
  UPDATE storage_budget SET used_bytes=used_bytes+bytes_delta,used_rows=used_rows+rows_delta
   WHERE id AND (bytes_delta<=0 OR used_bytes+bytes_delta<=max_bytes)
    AND (rows_delta<=0 OR used_rows+rows_delta<=max_rows) RETURNING used_bytes INTO remaining;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 END IF;
 IF control_bytes_delta<>0 OR control_rows_delta<>0 THEN
  UPDATE control_budget SET used_bytes=used_bytes+control_bytes_delta,used_rows=used_rows+control_rows_delta
   WHERE id AND (control_bytes_delta<=0 OR used_bytes+control_bytes_delta<=max_bytes)
    AND (control_rows_delta<=0 OR used_rows+control_rows_delta<=max_rows) RETURNING used_bytes INTO remaining;
  IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 END IF;
 RETURN NULL;
END $$;
COMMIT;
