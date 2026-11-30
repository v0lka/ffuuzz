ALTER TABLE artifacts ADD COLUMN state TEXT NOT NULL DEFAULT 'READY'
    CHECK (state IN ('PENDING','READY','FAILED'));
ALTER TABLE artifacts ADD COLUMN error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE artifacts ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';
CREATE INDEX artifacts_publication_idx ON artifacts(id) WHERE state <> 'READY';
