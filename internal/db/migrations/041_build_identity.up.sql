BEGIN;
ALTER TABLE campaign_runs ADD COLUMN build_info JSONB NOT NULL DEFAULT 'null'::jsonb;
CREATE OR REPLACE FUNCTION ffuuzz_immutable_run_inputs() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.build_info,NEW.source_run_id,NEW.id,NEW.campaign_id,NEW.created_at,NEW.seed,NEW.config_version,NEW.algorithm_version,NEW.config,NEW.recording_ids)
 IS DISTINCT FROM (OLD.build_info,OLD.source_run_id,OLD.id,OLD.campaign_id,OLD.created_at,OLD.seed,OLD.config_version,OLD.algorithm_version,OLD.config,OLD.recording_ids)
 OR (OLD.corpus_sha256<>'' AND NEW.corpus_sha256<>OLD.corpus_sha256) THEN
  RAISE EXCEPTION 'immutable campaign run inputs';
 END IF;
 RETURN NEW;
END $$;

UPDATE storage_budget SET used_bytes=used_bytes+(SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))-ffuuzz_payload_size(to_jsonb(r)-'build_info')),0) FROM campaign_runs r) WHERE id;
COMMIT;
