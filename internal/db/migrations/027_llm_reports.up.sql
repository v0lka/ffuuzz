BEGIN;
-- Retain bounded redacted inputs and generated text independently of exports.
CREATE TABLE llm_reports (
 id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 status TEXT NOT NULL CHECK(status IN ('queued','running','succeeded','failed','cancelled','interrupted')),
 advisory BOOLEAN NOT NULL DEFAULT TRUE CHECK(advisory),
 selected INTEGER NOT NULL CHECK(selected BETWEEN 1 AND 100),
 source_as_of TIMESTAMPTZ NOT NULL,
 created_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL,
 deadline_at TIMESTAMPTZ NOT NULL,
 finished_at TIMESTAMPTZ,
 input_sha256 TEXT NOT NULL CHECK(input_sha256 ~ '^[0-9a-f]{64}$'),
 prompt_version TEXT NOT NULL,
 model_requested TEXT NOT NULL,
 model_used TEXT NOT NULL DEFAULT '',
 error_code TEXT NOT NULL DEFAULT '',
 outcome_unknown BOOLEAN NOT NULL DEFAULT FALSE,
 content TEXT NOT NULL DEFAULT '' CHECK(octet_length(content)<=32768),
 -- Reserve JSON-escaped output space so completion remains possible at capacity.
 storage_reserve TEXT NOT NULL DEFAULT repeat(' ',131072) CHECK(octet_length(storage_reserve)<=131072),
 key_hash TEXT NOT NULL UNIQUE,
 fingerprint TEXT NOT NULL,
 input_json TEXT NOT NULL CHECK(jsonb_typeof(input_json::jsonb)='array' AND octet_length(input_json)<=65536),
 CHECK((status IN ('queued','running')) = (finished_at IS NULL))
);
CREATE INDEX llm_reports_page ON llm_reports(campaign_id,created_at DESC,id DESC);
-- Use the existing quota and statement-lock order for every mutation.
CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON llm_reports FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON llm_reports REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON llm_reports REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON llm_reports REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement();
COMMIT;
