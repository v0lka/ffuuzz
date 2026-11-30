import type { Campaign, CampaignStats, RecordingSession } from "@/types/api";

// Complete wire fixtures keep boundary checks exercised in component tests.
const at = "2026-10-19T10:00:00Z";
export const campaignFixture: Campaign = { id: "campaign-1", name: "Campaign", status: "RUNNING", active_run_id: "55555555-5555-4555-8555-555555555555", created_at: at, updated_at: at };
export const statsFixture: CampaignStats = { campaign_id: campaignFixture.id, run_id: campaignFixture.active_run_id, status: "RUNNING", tests_total: 0, tests_per_sec: 0, timeouts: 0, server_errors: 0, latency_regressions: 0, regex_matches: 0, last_activity_at: at, recording_selection: { available: true, selected: 0, found: 0, exchanges: 0 } };
export const recordingFixture: RecordingSession = { id: "recording-1", schema_version: 1, created_at: at, kind: "independent", source: "proxy", target: { scheme: "https", host: "example.test", port: 443, path: "/" }, entries: [{ request_id: "request-1", started_at: at, duration_ms: 0, request: { method: "GET", path: "/", body_truncated: false }, response: { status: 200, body_truncated: false } }] };
