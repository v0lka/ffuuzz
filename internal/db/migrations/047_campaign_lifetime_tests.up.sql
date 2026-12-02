BEGIN;

-- Campaign totals accumulate across runs and must outlive a 32-bit counter.
-- UPDATE OF binds the projection trigger to this column, so recreate it atomically.
DROP TRIGGER campaign_run_projection ON campaigns;
ALTER TABLE campaigns ALTER COLUMN tests_done TYPE BIGINT;
CREATE TRIGGER campaign_run_projection AFTER UPDATE OF status,tests_done,findings_total ON campaigns
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_campaign_run_projection();

COMMIT;
