ALTER TABLE exchanges
    ADD COLUMN IF NOT EXISTS req_schema_hints JSONB;
