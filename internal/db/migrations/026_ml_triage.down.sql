BEGIN;
-- Delete under the quota triggers before removing the tables.
DELETE FROM ml_triage_runs;
DELETE FROM ml_triage_models;
DROP TABLE ml_triage_runs;
DROP TABLE ml_triage_models;
COMMIT;
