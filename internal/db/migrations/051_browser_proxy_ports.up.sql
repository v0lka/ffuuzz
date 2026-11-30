BEGIN;
-- The existing control reserve includes this bounded immutable socket identity.
ALTER TABLE browser_capture_sessions ADD COLUMN proxy_port INTEGER NOT NULL DEFAULT -1
 CHECK(proxy_port BETWEEN -1 AND 65535);
-- Legacy rows have unknown endpoints; new rows are known to precede any launch.
ALTER TABLE browser_capture_sessions ALTER COLUMN proxy_port SET DEFAULT 0;
CREATE UNIQUE INDEX browser_capture_proxy_unconfirmed ON browser_capture_sessions(proxy_port)
 WHERE proxy_port>0 AND progress->'process_exited' IS DISTINCT FROM 'true'::jsonb;
CREATE INDEX browser_capture_proxy_legacy_unknown ON browser_capture_sessions(id)
 WHERE proxy_port=-1 AND progress->'process_exited' IS DISTINCT FROM 'true'::jsonb;
CREATE FUNCTION ffuuzz_browser_proxy_port_immutable() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.proxy_port>0 AND NEW.proxy_port<>OLD.proxy_port THEN
  RAISE EXCEPTION 'FFUUZZ_BROWSER_PROXY_PORT_IMMUTABLE' USING ERRCODE='55000';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER browser_proxy_port_immutable BEFORE UPDATE OF proxy_port ON browser_capture_sessions
 FOR EACH ROW EXECUTE FUNCTION ffuuzz_browser_proxy_port_immutable();
COMMIT;
