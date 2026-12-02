BEGIN;
-- Preserve old bytes without guessing whether unrelated captures form a scenario.
ALTER TABLE recordings ADD COLUMN kind TEXT NOT NULL DEFAULT 'unclassified'
    CHECK (kind IN ('independent', 'scenario', 'unclassified'));
ALTER TABLE recordings ADD COLUMN source TEXT NOT NULL DEFAULT 'legacy'
    CHECK (source IN ('legacy', 'proxy', 'har', 'openapi', 'crawl', 'json'));
ALTER TABLE recordings ADD COLUMN appendable BOOLEAN NOT NULL DEFAULT FALSE
    CHECK (NOT appendable OR (kind = 'independent' AND source = 'proxy'));
-- ALTER adds logical metadata without firing DML quota triggers; account for it once.
UPDATE storage_budget SET used_bytes = used_bytes + (
    SELECT COALESCE(SUM(octet_length(to_jsonb(r)::text) -
        octet_length((to_jsonb(r)-ARRAY['kind','source','appendable'])::text)),0) FROM recordings r
) WHERE id;
UPDATE recordings r SET kind = 'independent' WHERE entry_count <= 1
 AND NOT EXISTS (SELECT 1 FROM exchanges e WHERE e.recording_id=r.id OFFSET 1 LIMIT 1);

-- Only live proxy example buckets are appendable; scenarios retain their identity.
DROP INDEX IF EXISTS idx_recordings_endpoint;
CREATE UNIQUE INDEX idx_recordings_endpoint ON recordings(target_scheme,target_host,target_port,target_path)
    WHERE target_path <> '' AND appendable;
-- Imports and sealed scenarios still participate in the paginated endpoint catalogue.
CREATE INDEX idx_recordings_catalogue ON recordings(target_scheme,target_host,target_port,target_path);
COMMIT;
