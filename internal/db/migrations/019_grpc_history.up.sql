BEGIN;
-- Native gRPC recordings, campaigns and criteria share the logical storage quota.
CREATE TABLE grpc_objects (
 id UUID PRIMARY KEY,
 kind TEXT NOT NULL CHECK(kind IN ('recording','campaign','finding')),
 parent_id UUID,
 status TEXT NOT NULL DEFAULT '',
 data JSONB NOT NULL CHECK(octet_length(data::text)<=16777216),
 created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX grpc_objects_page ON grpc_objects(kind,parent_id,created_at DESC,id);
CREATE INDEX grpc_objects_active ON grpc_objects(kind,status) WHERE kind='campaign';
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON grpc_objects FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON grpc_objects REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON grpc_objects REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON grpc_objects REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
