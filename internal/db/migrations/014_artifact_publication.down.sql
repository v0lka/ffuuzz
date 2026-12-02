DROP INDEX artifacts_publication_idx;
ALTER TABLE artifacts DROP COLUMN sha256, DROP COLUMN error_code, DROP COLUMN state;
