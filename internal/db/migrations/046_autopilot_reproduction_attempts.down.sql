BEGIN;
SELECT id FROM storage_budget WHERE id FOR UPDATE;
UPDATE storage_budget SET used_bytes=used_bytes-(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0) FROM autopilot_reproduction_attempts r),
 used_rows=used_rows-(SELECT count(*) FROM autopilot_reproduction_attempts) WHERE id;
DROP TABLE autopilot_reproduction_attempts;
DROP FUNCTION ffuuzz_autopilot_attempt_immutable();
COMMIT;
