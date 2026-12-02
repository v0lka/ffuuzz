BEGIN;

-- Apply the same unknown-path policy to databases already past migration 003.
DROP INDEX idx_recordings_endpoint;
CREATE UNIQUE INDEX idx_recordings_endpoint
  ON recordings(target_scheme, target_host, target_port, target_path)
  WHERE target_path <> '';

COMMIT;
