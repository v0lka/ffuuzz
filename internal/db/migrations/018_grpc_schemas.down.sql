BEGIN;
-- Release logical storage through the active quota trigger before dropping data.
DELETE FROM grpc_schemas;
DROP TABLE grpc_schemas;
COMMIT;
