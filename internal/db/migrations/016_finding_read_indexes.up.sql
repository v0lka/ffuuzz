-- Find the latest receipt without scanning all artifacts; also index the FK.
CREATE INDEX idx_artifacts_finding_latest ON artifacts(finding_id, created_at DESC, id DESC);

-- Serve bounded global pages in their stable display order.
CREATE INDEX idx_findings_recent ON findings(created_at DESC, id DESC);

-- Start at one campaign instead of sorting every finding in that campaign.
CREATE INDEX idx_findings_campaign_recent ON findings(campaign_id, created_at DESC, id DESC);

-- Status-only lists are used across campaigns by the existing consumers.
CREATE INDEX idx_findings_status_recent ON findings(status, created_at DESC, id DESC);
