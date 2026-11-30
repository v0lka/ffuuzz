-- Downgrade cannot safely merge independently imported scenarios at one endpoint.
BEGIN;
DROP INDEX IF EXISTS idx_recordings_catalogue;
UPDATE storage_budget SET used_bytes = used_bytes - (
    SELECT COALESCE(SUM(octet_length(to_jsonb(r)::text) -
        octet_length((to_jsonb(r)-ARRAY['kind','source','appendable'])::text)),0) FROM recordings r
) WHERE id;
DROP INDEX IF EXISTS idx_recordings_endpoint;
ALTER TABLE recordings DROP COLUMN appendable, DROP COLUMN kind, DROP COLUMN source;
CREATE UNIQUE INDEX idx_recordings_endpoint ON recordings(target_scheme,target_host,target_port,target_path)
    WHERE target_path <> '';
COMMIT;
