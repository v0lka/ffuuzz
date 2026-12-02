-- Read pending groups and notification counts without loading request payloads.
CREATE INDEX idx_findings_pending_group ON findings(campaign_id,created_at,id) WHERE group_id IS NULL AND status='CONFIRMED';
CREATE INDEX idx_findings_critical_notice ON findings(campaign_id,created_at DESC,id DESC) WHERE status='CONFIRMED' AND severity='CRITICAL';
