BEGIN;
-- Delete through quota triggers before removing this protocol's history.
DELETE FROM grpc_objects;
DROP TABLE grpc_objects;
COMMIT;
