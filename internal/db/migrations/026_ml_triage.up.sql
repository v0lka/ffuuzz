BEGIN;
-- Keep private fitted parameters and human-review snapshots out of API summaries.
CREATE TABLE ml_triage_models (
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 created_at TIMESTAMPTZ NOT NULL,
 model_digest TEXT NOT NULL CHECK(model_digest ~ '^[0-9a-f]{64}$'),
 summary JSONB NOT NULL CHECK(jsonb_typeof(summary)='object' AND octet_length(summary::text)<=262144),
 model_json TEXT NOT NULL CHECK(octet_length(model_json)<=2097152),
 samples_json TEXT NOT NULL CHECK(octet_length(samples_json)<=2097152),
 UNIQUE(campaign_id,model_digest)
);
CREATE INDEX ml_triage_models_page ON ml_triage_models(campaign_id,created_at DESC,id DESC);
-- Finished snapshots preserve advice without modifying formal findings.
CREATE TABLE ml_triage_runs (
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 model_id UUID NOT NULL REFERENCES ml_triage_models(id) ON DELETE CASCADE,
 created_at TIMESTAMPTZ NOT NULL,
 input_sha256 TEXT NOT NULL CHECK(input_sha256 ~ '^[0-9a-f]{64}$'),
 data JSONB NOT NULL CHECK(octet_length(data::text)<=524288),
 CHECK(jsonb_typeof(data->'summary')='object'),
 CHECK(jsonb_typeof(data->'items')='array' AND jsonb_array_length(data->'items')<=200),
 UNIQUE(campaign_id,input_sha256)
);
CREATE INDEX ml_triage_runs_page ON ml_triage_runs(campaign_id,created_at DESC,id DESC);
-- Apply the existing database quota and lock ordering to both new tables.
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['ml_triage_models','ml_triage_runs'] LOOP
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
COMMIT;
