BEGIN;

-- Reverting can fail if unknown-path sessions share an origin. The transaction
-- then retains the partial index and all data; rollback never deletes sessions.
DROP INDEX idx_recordings_endpoint;
CREATE UNIQUE INDEX idx_recordings_endpoint
  ON recordings(target_scheme, target_host, target_port, target_path);

COMMIT;
