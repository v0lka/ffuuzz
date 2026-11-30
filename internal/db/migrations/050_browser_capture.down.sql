BEGIN;
SELECT id FROM storage_budget WHERE id FOR UPDATE;
-- Deletions use the live accounting triggers before dropping their tables.
DELETE FROM browser_capture_recordings;
DELETE FROM browser_capture_sessions;
DROP TABLE browser_capture_recordings;
DROP TABLE browser_capture_sessions;
DROP FUNCTION ffuuzz_browser_capture_control();
COMMIT;
