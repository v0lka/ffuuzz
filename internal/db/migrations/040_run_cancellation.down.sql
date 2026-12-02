BEGIN;
DROP TRIGGER run_control_sync ON campaign_runs;
DROP TRIGGER run_control_sync ON grpc_objects;
DROP TRIGGER run_control_sync ON crawl_jobs;
DROP FUNCTION ffuuzz_sync_run_control();
DROP TABLE run_controls;
DROP FUNCTION ffuuzz_run_control_capacity();
DROP TABLE run_control_budget;
COMMIT;
