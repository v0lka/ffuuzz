-- Transition tables aggregate a statement without rewriting the quota per row.
-- Keep the BEFORE STATEMENT lock from migration 015 to serialize all writers.
BEGIN;
CREATE FUNCTION ffuuzz_storage_guard_statement() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
 bytes_delta BIGINT := 0;
 rows_delta BIGINT := 0;
 old_bytes BIGINT := 0;
 old_count BIGINT := 0;
 remaining BIGINT;
BEGIN
 -- PostgreSQL supplies only the transition relations belonging to this event.
 IF TG_OP <> 'DELETE' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*)
   INTO bytes_delta,rows_delta FROM new_rows r;
 END IF;
 IF TG_OP <> 'INSERT' THEN
  SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0),COUNT(*)
   INTO old_bytes,old_count FROM old_rows r;
  bytes_delta := bytes_delta - old_bytes;
  rows_delta := rows_delta - old_count;
 END IF;

 -- Empty statements and operational updates need no new budget tuple.
 IF bytes_delta = 0 AND rows_delta = 0 THEN RETURN NULL; END IF;
 UPDATE storage_budget SET used_bytes=used_bytes+bytes_delta,used_rows=used_rows+rows_delta
  WHERE id AND (bytes_delta<=0 OR used_bytes+bytes_delta<=max_bytes)
   AND (rows_delta<=0 OR used_rows+rows_delta<=max_rows)
  RETURNING used_bytes INTO remaining;
 IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 RETURN NULL;
END $$;

-- Replace triggers transactionally; retain the old function for rollback.
DO $$
DECLARE tbl TEXT;
BEGIN
 FOREACH tbl IN ARRAY ARRAY['recordings','exchanges','campaigns','campaign_recordings','findings','artifacts','baseline_snapshots','crawl_jobs','operation_requests'] LOOP
  EXECUTE format('DROP TRIGGER storage_budget_guard ON %I',tbl);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',tbl);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',tbl);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',tbl);
 END LOOP;
END $$;
COMMIT;
