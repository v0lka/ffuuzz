BEGIN;
-- Reclaim exactly the charged rows before dropping their accounting triggers.
DELETE FROM autopilot_snapshots;
DELETE FROM autopilot_tasks;
DROP TABLE autopilot_snapshots;
DROP FUNCTION ffuuzz_autopilot_snapshot_immutable();
DROP TABLE autopilot_task_controls;
DROP FUNCTION ffuuzz_autopilot_control_capacity();
DROP TABLE autopilot_control_budget;
DROP TABLE autopilot_tasks;
COMMIT;
