DO $$ DECLARE tbl RECORD;
BEGIN
 FOR tbl IN SELECT tablename FROM pg_tables WHERE schemaname=current_schema() LOOP
  EXECUTE format('DROP TRIGGER IF EXISTS runtime_owner_guard ON %I',tbl.tablename);
 END LOOP;
END $$;
DROP FUNCTION ffuuzz_check_runtime_owner();
DROP TABLE runtime_owner;
