BEGIN;
-- Store a bounded immutable snapshot, without text, vocabulary or centroids.
CREATE TABLE response_cluster_runs(
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 created_at TIMESTAMPTZ NOT NULL,
 data JSONB NOT NULL CHECK(octet_length(data::text)<=262144),
 CHECK(jsonb_typeof(data->'summary')='object'),
 CHECK(jsonb_typeof(data->'items')='array' AND jsonb_array_length(data->'items')<=200)
);
CREATE INDEX response_cluster_runs_page ON response_cluster_runs(campaign_id,created_at DESC,id DESC);
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON response_cluster_runs FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON response_cluster_runs REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON response_cluster_runs REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON response_cluster_runs REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
