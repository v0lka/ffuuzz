CREATE TABLE storage_budget (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 used_bytes BIGINT NOT NULL DEFAULT 0 CHECK(used_bytes>=0),
 used_rows BIGINT NOT NULL DEFAULT 0 CHECK(used_rows>=0),
 max_bytes BIGINT NOT NULL DEFAULT 1073741824 CHECK(max_bytes>0),
 max_rows BIGINT NOT NULL DEFAULT 1000000 CHECK(max_rows>0)
);
INSERT INTO storage_budget(id) VALUES(TRUE);

-- Count logical JSON bytes so toasted/compressed values cannot evade the budget.
-- State transitions remain possible at capacity: operational fields are excluded.
CREATE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','tests_done','findings_total','execution_stats'])::text)::bigint
$$;
CREATE FUNCTION ffuuzz_storage_guard() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE bytes_delta BIGINT:=0; rows_delta BIGINT:=0; remaining BIGINT;
BEGIN
 IF TG_OP<>'DELETE' THEN bytes_delta:=ffuuzz_payload_size(to_jsonb(NEW)); rows_delta:=1; END IF;
 IF TG_OP<>'INSERT' THEN bytes_delta:=bytes_delta-ffuuzz_payload_size(to_jsonb(OLD)); rows_delta:=rows_delta-1; END IF;
 UPDATE storage_budget SET used_bytes=used_bytes+bytes_delta,used_rows=used_rows+rows_delta
 WHERE id AND (bytes_delta<=0 OR used_bytes+bytes_delta<=max_bytes)
 AND (rows_delta<=0 OR used_rows+rows_delta<=max_rows) RETURNING used_bytes INTO remaining;
 IF NOT FOUND THEN RAISE EXCEPTION 'FFUUZZ_STORAGE_LIMIT' USING ERRCODE='53100'; END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; END IF; RETURN NEW;
END $$;
CREATE FUNCTION ffuuzz_storage_lock() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 PERFORM id FROM storage_budget WHERE id FOR UPDATE;
 RETURN NULL;
END $$;
DO $$
DECLARE tbl TEXT; current_bytes BIGINT; current_rows BIGINT;
BEGIN
 FOREACH tbl IN ARRAY ARRAY['recordings','exchanges','campaigns','campaign_recordings','findings','artifacts','baseline_snapshots','crawl_jobs','operation_requests'] LOOP
  EXECUTE format('SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(t))),0),COUNT(*) FROM %I t',tbl) INTO current_bytes,current_rows;
  UPDATE storage_budget SET used_bytes=used_bytes+current_bytes,used_rows=used_rows+current_rows WHERE id;
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',tbl);
  EXECUTE format('CREATE TRIGGER storage_budget_guard AFTER INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION ffuuzz_storage_guard()',tbl);
 END LOOP;
END $$;
