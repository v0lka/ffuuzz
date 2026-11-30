BEGIN;
-- Release accounted payloads before removing their quota triggers.
DELETE FROM response_cluster_runs;
DROP TABLE response_cluster_runs;
COMMIT;
