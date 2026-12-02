BEGIN;
-- Retain descriptors without raw sources or source comments.
CREATE TABLE grpc_schemas (
 id UUID PRIMARY KEY,
 digest TEXT NOT NULL UNIQUE CHECK(digest ~ '^[0-9a-f]{64}$'),
 descriptor_set BYTEA NOT NULL CHECK(octet_length(descriptor_set) BETWEEN 1 AND 2097152),
 catalog JSONB NOT NULL CHECK(octet_length(catalog::text) <= 524288),
 created_at TIMESTAMPTZ NOT NULL
);

-- Schema storage participates in the same transactional quota as HTTP history.
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON grpc_schemas FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON grpc_schemas REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON grpc_schemas REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON grpc_schemas REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
