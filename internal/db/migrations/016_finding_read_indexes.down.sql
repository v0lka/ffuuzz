-- Remove only the indexes introduced here; findings and receipts remain intact.
DROP INDEX idx_findings_status_recent;
DROP INDEX idx_findings_campaign_recent;
DROP INDEX idx_findings_recent;
DROP INDEX idx_artifacts_finding_latest;
