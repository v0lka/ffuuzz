BEGIN;
-- Downgrading must never silently forget file deletion that is still due.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM history_artifact_deletions) THEN
  RAISE EXCEPTION 'finish pending artifact deletion before downgrading';
 END IF;
END $$;
DROP TABLE history_artifact_deletions;
COMMIT;
