BEGIN;
-- Migration copies existing evidence; its private allowance cannot admit writers.
SELECT id FROM storage_budget WHERE id FOR UPDATE;
CREATE TEMP TABLE learning_history_limits ON COMMIT DROP AS
 SELECT max_bytes,max_rows FROM storage_budget WHERE id;
UPDATE storage_budget SET max_bytes=9223372036854775807,max_rows=9223372036854775807 WHERE id;
-- Campaign ownership supports both plain and partitioned findings. Finding
-- association is checked under a row lock by the consumer store; a direct FK
-- to findings(id) would prevent the supported partition layout transition.
CREATE TABLE finding_reviews (
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 finding_id UUID NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>0),
 created_at TIMESTAMPTZ NOT NULL,
 data JSONB NOT NULL CHECK(octet_length(data::text)<=65536),
 UNIQUE(finding_id,revision)
);
CREATE INDEX finding_reviews_campaign ON finding_reviews(campaign_id,finding_id,revision DESC);
CREATE TABLE finding_analysis_runs (
 id UUID PRIMARY KEY,
 sequence BIGSERIAL UNIQUE NOT NULL,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 finding_id UUID NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('running','succeeded','failed','interrupted')),
 started_at TIMESTAMPTZ NOT NULL,
 data JSONB NOT NULL CHECK(octet_length(data::text)<=524288),
 input_json TEXT NOT NULL DEFAULT '' CHECK(octet_length(input_json)<=131072)
);
CREATE INDEX finding_analysis_page ON finding_analysis_runs(finding_id,sequence DESC);
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['finding_reviews','finding_analysis_runs'] LOOP
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
-- Retain previous successful output without inventing input/prompt provenance.
INSERT INTO finding_analysis_runs(id,campaign_id,finding_id,status,started_at,data)
SELECT gen_random_uuid(),f.campaign_id,f.id,'succeeded',f.created_at,
 jsonb_build_object('finding_id',f.id,'status','succeeded','started_at',f.created_at,
 'evidence_schema_version',0,'input_sha256','','prompt_version','legacy/unknown',
 'model_requested','unknown','model_used',COALESCE(f.llm_analysis->>'model_used','unknown'),
 'analysis',f.llm_analysis)
FROM findings f WHERE f.llm_analysis IS NOT NULL AND f.llm_analysis<>'null'::jsonb;
-- Keep the JSON identity equal to the row identity, including migrated runs.
UPDATE finding_analysis_runs SET data=data || jsonb_build_object('id',id);
-- Preserve configured caps even when retained history now exceeds them.
UPDATE storage_budget SET max_bytes=(SELECT max_bytes FROM learning_history_limits),
 max_rows=(SELECT max_rows FROM learning_history_limits) WHERE id;
COMMIT;
