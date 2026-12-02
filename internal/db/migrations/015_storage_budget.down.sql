DO $$ DECLARE tbl TEXT; BEGIN
 FOREACH tbl IN ARRAY ARRAY['recordings','exchanges','campaigns','campaign_recordings','findings','artifacts','baseline_snapshots','crawl_jobs','operation_requests'] LOOP
 EXECUTE format('DROP TRIGGER storage_budget_lock ON %I',tbl);
 EXECUTE format('DROP TRIGGER storage_budget_guard ON %I',tbl);
 END LOOP;
END $$;
DROP FUNCTION ffuuzz_storage_guard();
DROP FUNCTION ffuuzz_storage_lock();
DROP FUNCTION ffuuzz_payload_size(JSONB);
DROP TABLE storage_budget;
