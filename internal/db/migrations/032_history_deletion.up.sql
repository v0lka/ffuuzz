BEGIN;
-- A committed deletion retains its file cleanup receipt across crashes. These
-- bounded operational receipts consume no evidence quota, so deletion also
-- works at capacity. New deletion batches must drain existing receipts first.
CREATE TABLE history_artifact_deletions (
 finding_id UUID PRIMARY KEY,
 campaign_id UUID NOT NULL,
 artifact_root TEXT NOT NULL CHECK(octet_length(artifact_root) BETWEEN 1 AND 4096),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- No foreign keys: receipts deliberately outlive deleted research data.
CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON history_artifact_deletions
 FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner();
COMMIT;
