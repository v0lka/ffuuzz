CREATE TABLE baseline_snapshots (
    campaign_id UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
    request_key TEXT NOT NULL CHECK (request_key ~ '^[0-9a-f]{64}$'),
    measured_at TIMESTAMPTZ NOT NULL,
	measured_at_ns BIGINT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    snapshot JSONB NOT NULL,
    PRIMARY KEY (campaign_id, request_key),
    CHECK (expires_at >= measured_at)
);
CREATE INDEX idx_baseline_snapshots_campaign_measured
    ON baseline_snapshots (campaign_id, measured_at DESC, request_key);
