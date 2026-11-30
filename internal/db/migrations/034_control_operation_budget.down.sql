BEGIN;
UPDATE storage_budget SET used_bytes=used_bytes+control_bytes,used_rows=used_rows+control_rows WHERE id;
ALTER TABLE storage_budget DROP COLUMN control_bytes, DROP COLUMN control_rows,
 DROP COLUMN max_control_bytes, DROP COLUMN max_control_rows;
CREATE OR REPLACE FUNCTION ffuuzz_storage_guard_statement() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE bytes_delta BIGINT:=0; rows_delta BIGINT:=0; old_bytes BIGINT:=0; old_count BIGINT:=0; remaining BIGINT;
BEGIN
 IF TG_OP<>'DELETE' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO bytes_delta,rows_delta FROM new_rows r;
 END IF;
 IF TG_OP<>'INSERT' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*) INTO old_bytes,old_count FROM old_rows r;
 END IF;
 bytes_delta:=bytes_delta-old_bytes;rows_delta:=rows_delta-old_count;
 IF bytes_delta=0 AND rows_delta=0 THEN RETURN NULL; END IF;
 UPDATE storage_budget SET used_bytes=used_bytes+bytes_delta,used_rows=used_rows+rows_delta
 WHERE id AND (bytes_delta<=0 OR used_bytes+bytes_delta<=max_bytes)
 AND (rows_delta<=0 OR used_rows+rows_delta<=max_rows) RETURNING used_bytes INTO remaining;
 IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 RETURN NULL;
END $$;
COMMIT;
