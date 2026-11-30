-- Physical replicas carry the same identity; unrelated databases cannot serve reads.
CREATE TABLE ffuuzz_database_identity (
    id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
    instance_id UUID NOT NULL DEFAULT gen_random_uuid()
);
INSERT INTO ffuuzz_database_identity(id) VALUES(TRUE);

-- Populate only when explicitly enabled; ordinary startup keeps live counters.
CREATE MATERIALIZED VIEW ffuuzz_dashboard_summary AS
SELECT TRUE AS id, statement_timestamp() AS as_of,
 (SELECT COUNT(*) FROM recordings) AS recordings,
 (SELECT COUNT(*) FROM campaigns) AS campaigns,
 (SELECT COUNT(*) FROM campaigns WHERE status='RUNNING') AS active_campaigns,
 (SELECT COUNT(*) FROM findings) AS findings
WITH NO DATA;
CREATE UNIQUE INDEX ffuuzz_dashboard_summary_identity ON ffuuzz_dashboard_summary(id);
