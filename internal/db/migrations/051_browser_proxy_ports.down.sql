BEGIN;
DROP TRIGGER browser_proxy_port_immutable ON browser_capture_sessions;
DROP FUNCTION ffuuzz_browser_proxy_port_immutable();
DROP INDEX browser_capture_proxy_unconfirmed;
DROP INDEX browser_capture_proxy_legacy_unknown;
ALTER TABLE browser_capture_sessions DROP COLUMN proxy_port;
COMMIT;
