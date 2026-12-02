BEGIN;
SELECT id FROM storage_budget WHERE id FOR UPDATE;
-- True and false have different JSON lengths; reverse the exact retained delta.
UPDATE storage_budget SET used_bytes=used_bytes - (
 SELECT COALESCE(SUM(octet_length(CASE WHEN req_force_query
  THEN ', "req_force_query": true' ELSE ', "req_force_query": false' END)),0)
 FROM exchanges
) WHERE id;
ALTER TABLE exchanges DROP COLUMN req_force_query;
COMMIT;
