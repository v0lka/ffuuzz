-- A new owner waits for protected transactions before publishing its generation.
CREATE TABLE runtime_owner (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 generation BIGINT NOT NULL DEFAULT 0,
 backend_pid INTEGER,
 backend_start TIMESTAMPTZ
);
INSERT INTO runtime_owner(id) VALUES(TRUE);

-- Runtime pools carry a fixed generation; administrative pools remain explicit.
CREATE FUNCTION ffuuzz_check_runtime_owner() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE expected TEXT; owner runtime_owner%ROWTYPE;
BEGIN
 expected := current_setting('ffuuzz.runtime_generation', TRUE);
 IF expected IS NULL OR expected='' THEN RETURN NULL; END IF;
 SELECT * INTO owner FROM runtime_owner WHERE id FOR SHARE;
 IF expected<>owner.generation::text OR NOT EXISTS (
  SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid
  WHERE l.locktype='advisory' AND l.classid=1774::oid AND l.objid=2494645897::oid
   AND l.objsubid=1 AND l.granted AND l.mode='ExclusiveLock'
   AND l.database=(SELECT oid FROM pg_database WHERE datname=current_database())
   AND l.pid=owner.backend_pid AND a.backend_start=owner.backend_start
 ) THEN
  RAISE EXCEPTION 'FFUUZZ_RUNTIME_OWNERSHIP_LOST' USING ERRCODE='55000';
 END IF;
 RETURN NULL;
END $$;

-- Statement triggers cover application writes, including counter-only updates.
DO $$ DECLARE tbl RECORD;
BEGIN
 FOR tbl IN SELECT tablename FROM pg_tables WHERE schemaname=current_schema()
  AND tablename NOT IN ('runtime_owner','schema_migrations') LOOP
  EXECUTE format('CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()',tbl.tablename);
 END LOOP;
END $$;
