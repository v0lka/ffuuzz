BEGIN;

-- Legacy sessions may contain several endpoints. Retain their IDs, exchanges,
-- and references; an empty path means the session's endpoint is unknown.
ALTER TABLE recordings ADD COLUMN target_path TEXT NOT NULL DEFAULT '';

-- Known endpoints stay unique. Legacy sessions can share an unknown path.
CREATE UNIQUE INDEX idx_recordings_endpoint
  ON recordings(target_scheme, target_host, target_port, target_path)
  WHERE target_path <> '';

COMMIT;
