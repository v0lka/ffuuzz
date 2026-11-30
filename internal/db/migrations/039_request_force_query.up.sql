BEGIN;
-- Existing requests cannot recover an absent marker; new captures retain it explicitly.
SELECT id FROM storage_budget WHERE id FOR UPDATE;
ALTER TABLE exchanges ADD COLUMN req_force_query BOOLEAN NOT NULL DEFAULT FALSE;

-- Every existing JSON row gains exactly this field and its comma-space separator.
-- Count rows instead of materializing all retained request and response payloads.
UPDATE storage_budget SET used_bytes=used_bytes +
 (SELECT COUNT(*) FROM exchanges) * octet_length(', "req_force_query": false') WHERE id;
COMMIT;
