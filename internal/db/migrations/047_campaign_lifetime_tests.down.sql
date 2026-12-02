BEGIN;

-- Reject totals outside INTEGER capacity rather than resetting campaign history.
-- A failed cast rolls back the trigger replacement together with the column type.
DROP TRIGGER campaign_run_projection ON campaigns;
ALTER TABLE campaigns ALTER COLUMN tests_done TYPE INTEGER USING tests_done::INTEGER;
CREATE TRIGGER campaign_run_projection AFTER UPDATE OF status,tests_done,findings_total ON campaigns
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_campaign_run_projection();

COMMIT;
