BEGIN;
DELETE FROM autopilot_budget_permits;
DELETE FROM autopilot_budget_state;
DROP TABLE autopilot_budget_permits;
DROP TABLE autopilot_budget_state;
COMMIT;
