-- Restore row accounting without recalculating or rewriting existing budgets.
BEGIN;
DO $$
DECLARE tbl TEXT;
BEGIN
 FOREACH tbl IN ARRAY ARRAY['recordings','exchanges','campaigns','campaign_recordings','findings','artifacts','baseline_snapshots','crawl_jobs','operation_requests'] LOOP
  EXECUTE format('DROP TRIGGER storage_budget_insert ON %I',tbl);
  EXECUTE format('DROP TRIGGER storage_budget_update ON %I',tbl);
  EXECUTE format('DROP TRIGGER storage_budget_delete ON %I',tbl);
  EXECUTE format('CREATE TRIGGER storage_budget_guard AFTER INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION ffuuzz_storage_guard()',tbl);
 END LOOP;
END $$;
DROP FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
