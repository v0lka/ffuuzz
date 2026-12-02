BEGIN;
-- Release accounted bytes before removing quota-managed storage.
DELETE FROM llm_reports;
DROP TABLE llm_reports;
COMMIT;
