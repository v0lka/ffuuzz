CREATE TABLE crawl_jobs (
    id UUID PRIMARY KEY,
    status TEXT NOT NULL CHECK (status IN ('QUEUED','RUNNING','STOPPING','STOPPED','FINISHED','FAILED')),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    snapshot JSONB NOT NULL
);
CREATE INDEX idx_crawl_jobs_status ON crawl_jobs(status);
