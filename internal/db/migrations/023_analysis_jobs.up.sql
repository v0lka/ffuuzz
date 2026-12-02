BEGIN;
CREATE TABLE analysis_jobs(
 id UUID PRIMARY KEY,campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
 key_hash TEXT NOT NULL UNIQUE,fingerprint TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('queued','running','completed','partial','failed','cancelled','interrupted')),
 mode TEXT NOT NULL CHECK(mode IN ('missing','reanalyze')),retry_of TEXT NOT NULL DEFAULT '',model_requested TEXT NOT NULL CHECK(length(model_requested)<=512),
 created_at TIMESTAMPTZ NOT NULL,updated_at TIMESTAMPTZ NOT NULL,finished_at TIMESTAMPTZ,deadline_at TIMESTAMPTZ NOT NULL,
 cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,stop_reason TEXT NOT NULL DEFAULT '' CHECK(stop_reason IN ('','cancelled','interrupted')),
 error_code TEXT NOT NULL DEFAULT '' CHECK(length(error_code)<=64),total INTEGER NOT NULL DEFAULT 0 CHECK(total<=10000),queued INTEGER NOT NULL DEFAULT 0,running INTEGER NOT NULL DEFAULT 0 CHECK(running<=1),
 succeeded INTEGER NOT NULL DEFAULT 0,failed INTEGER NOT NULL DEFAULT 0,skipped INTEGER NOT NULL DEFAULT 0,cancelled INTEGER NOT NULL DEFAULT 0,interrupted INTEGER NOT NULL DEFAULT 0,
 CHECK(total=queued+running+succeeded+failed+skipped+cancelled+interrupted),
 CHECK(LEAST(total,queued,running,succeeded,failed,skipped,cancelled,interrupted)>=0)
);
CREATE UNIQUE INDEX analysis_jobs_active_campaign ON analysis_jobs(campaign_id) WHERE status IN ('queued','running');
CREATE INDEX analysis_jobs_page ON analysis_jobs(campaign_id,created_at DESC,id DESC);
CREATE TABLE analysis_job_items(
 job_id UUID NOT NULL REFERENCES analysis_jobs(id) ON DELETE CASCADE,ordinal INTEGER NOT NULL CHECK(ordinal>=0),finding_id UUID NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('queued','running','succeeded','failed','skipped','cancelled','interrupted')),
 analysis_id TEXT NOT NULL DEFAULT '' CHECK(length(analysis_id)<=36),error_code TEXT NOT NULL DEFAULT '' CHECK(length(error_code)<=64),outcome_unknown BOOLEAN NOT NULL DEFAULT FALSE,updated_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(job_id,ordinal),UNIQUE(job_id,finding_id)
);
CREATE INDEX analysis_job_items_pending ON analysis_job_items(job_id,ordinal) WHERE status='queued';
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['analysis_jobs','analysis_job_items'] LOOP
  EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
  EXECUTE format('CREATE TRIGGER storage_budget_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()',t);
 END LOOP;
END $$;
-- Reserve mutable item/job field capacity by excluding only bounded lifecycle
-- values, while IDs, selection and model provenance remain quota-accounted.
CREATE OR REPLACE FUNCTION ffuuzz_payload_size(value JSONB) RETURNS BIGINT LANGUAGE SQL IMMUTABLE AS $$
 SELECT octet_length((value - ARRAY['status','state','error_code','sha256','resource_id','size_bytes','updated_at','finished_at','confirmed_at','started_at','reproduce_status','reproduce_runs','reproduce_enqueued_at','tests_done','findings_total','execution_stats'] - CASE WHEN value ? 'job_id' AND value ? 'ordinal' THEN ARRAY['analysis_id','outcome_unknown'] WHEN value ? 'key_hash' AND value ? 'deadline_at' THEN ARRAY['queued','running','succeeded','failed','skipped','cancelled','interrupted','cancel_requested','stop_reason'] ELSE ARRAY[]::text[] END)::text)::bigint
$$;
COMMIT;
