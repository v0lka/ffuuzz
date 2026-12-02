import { afterEach, describe, expect, it, vi } from "vitest";
import { getCampaign, getCampaignConfig, getCampaignStats, listCampaigns, updateCampaign } from "@/api/campaigns";
import { getFinding, getFindingEvidence } from "@/api/findings";
import { getConfig } from "@/api/config";
import { getCrawl } from "@/api/crawl";
import { getRecording, listRecordings } from "@/api/recordings";
import { getCampaignVisualization } from "@/api/visualization";
import { getGRPCDetail, getGRPCObject, getGRPCOperation, getGRPCSchema } from "@/api/grpc";
import { getFindingFeatures, listFindingAnalyses, listFindingReviews } from "@/api/assessment";
import { campaignFixture, recordingFixture, statsFixture } from "@/test/api-fixtures";
import { configFixture } from "@/test/config-fixtures";
import { evidenceFixture, findingFixture } from "@/test/finding-fixtures";
import { visualizationFixture } from "@/test/visualization-fixtures";
import { grpcCampaign, grpcDetail, grpcIDs, grpcOperation, grpcSchema } from "@/test/grpc-fixtures";
import { attemptFixture, featuresFixture, reviewFixture } from "@/test/assessment-fixtures";
import { readCampaignStats } from "@/api/schemas";
import { analysisFixture } from "@/test/assessment-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";

const respond = (value: unknown) => vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(value), { status: 200 })));
afterEach(() => vi.unstubAllGlobals());

describe("runtime response validation", () => {
    it.each([
        ["campaign enum", () => getCampaign(campaignFixture.id), { ...campaignFixture, status: "done" }],
        ["campaign identity", () => getCampaign("foreign"), campaignFixture],
        ["campaign list row", () => listCampaigns(), [{ ...campaignFixture, progress: { tests_done: "2", findings_total: 0 } }]],
        ["campaign configuration", () => getCampaignConfig("c1"), { target: {}, limits: {}, mutations: [], anomaly: {}, triage: {} }],
        ["statistics strings", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, tests_total: "100" }],
        ["statistics negative", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, timeouts: -1 }],
        ["statistics empty run ID", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, run_id: "" }],
        ["statistics numeric run ID", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, run_id: 123 }],
        ["statistics null run ID", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, run_id: null }],
        ["statistics recording selection", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, recording_selection: { available: true, selected: 1, found: null, exchanges: 0 } }],
        ["statistics notifications", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, notifications: { critical_count: "2" } }],
        ["statistics visualization point", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, execution: { visualization: visualizationFixture({ points: [{ at: "broken", interval_seconds: 1, tests_total: 1, findings_total: 0, requests_sent: 1, tests_per_sec: 1, findings_per_sec: 0 }] }) } }],
        ["statistics visualization container", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, execution: { visualization: [] } }],
        ["statistics ML counters", () => getCampaignStats(statsFixture.campaign_id), { ...statsFixture, execution: { ml: { enabled: true, fits: "1" } } }],
        ["finding enum", () => getFinding(findingFixture.id), { ...findingFixture, type: "SUCCESS" }],
        ["finding details", () => getFinding(findingFixture.id), { ...findingFixture, details: { new_json_keys: "oops" } }],
        ["finding evidence sample", () => getFindingEvidence(findingFixture.id), { ...evidenceFixture, samples: [{ source: "sample", body: null }] }],
        ["finding evidence body", () => getFindingEvidence(findingFixture.id), { ...evidenceFixture, candidate_request: { ...evidenceFixture.candidate_request, body: { state: "ready", captured_bytes: "32", truncated: false } } }],
        ["settings nested field", () => getConfig(), { ...configFixture, tls: { ...configFixture.tls, disable_session_tickets: "false" } }],
        ["settings address representation", () => getConfig(), { ...configFixture, api_address: false }],
        ["settings cache representation", () => getConfig(), { ...configFixture, cert_cache: { ...configFixture.cert_cache, memory_only: "false" } }],
        ["settings LLM representation", () => getConfig(), { ...configFixture, llm: { ...configFixture.llm, model: 42 } }],
        ["anomaly boolean representation", () => getCampaignConfig("c1"), { ...defaultCampaignConfig, anomaly: { ...defaultCampaignConfig.anomaly, detect_diff: "true" } }],
        ["anomaly status bounds", () => getCampaignConfig("c1"), { ...defaultCampaignConfig, anomaly: { ...defaultCampaignConfig.anomaly, status_code_whitelist: [-1] } }],
        ["recording request", () => getRecording(recordingFixture.id, true), { ...recordingFixture, entries: [{ ...recordingFixture.entries![0], request: { method: 42, path: "/", body_truncated: false } }] }],
        ["recording list row", () => listRecordings(), [recordingFixture, { id: "incomplete" }]],
        ["visualization histogram", () => getCampaignVisualization("c1"), { campaign_id: "c1", status: "RUNNING", visualization: visualizationFixture({ latency: [{ label: "fast", count: -1 }] }) }],
        ["gRPC nested stats", () => getGRPCObject("campaign", grpcIDs.campaign), { ...grpcCampaign, stats: { attempts: 1 } }],
        ["gRPC operation status", () => getGRPCOperation(grpcIDs.operation), { ...grpcOperation, status: 0 }],
        ["gRPC operation result", () => getGRPCOperation(grpcIDs.operation), { ...grpcOperation, status: "COMPLETED", result: { status_code: 0 } }],
        ["gRPC schema method", () => getGRPCSchema(grpcIDs.schema), { ...grpcSchema, methods: [{ path: "/call" }] }],
        ["gRPC detail messages", () => getGRPCDetail("recording", grpcIDs.recording, false, new AbortController().signal), { ...grpcDetail, exchange: { ...grpcDetail.exchange, requests: [{ index: 0, bytes: -1, truncated: false }] } }],
        ["features metadata", () => getFindingFeatures("finding-1"), { ...featuresFixture, missing: [7] }],
        ["review label", () => listFindingReviews("finding-1"), [{ ...reviewFixture, label: "CONFIRMED" }]],
        ["analysis result", () => listFindingAnalyses("finding-1"), [{ ...attemptFixture, analysis: { confidence: "certain" } }]],
    ] as const)("rejects malformed %s", async (_name, read, value) => {
        respond(value);
        await expect(read()).rejects.toThrow();
    });

    it("accepts legacy optional counters, null Go collections and new extra fields", async () => {
        const value = { ...statsFixture, future_field: { enabled: true }, execution: { visualization: visualizationFixture({ points: null, latency: null, endpoints: null, status_codes: null }), future_execution_field: 0 } };
        respond(value);
        expect(await getCampaignStats(statsFixture.campaign_id)).toEqual(value);
        expect(readCampaignStats(value)).toEqual(value);
    });
    it("requires a complete statistics envelope instead of trusting two identifying keys", () => {
        expect(() => readCampaignStats({ campaign_id: "c1", status: "FINISHED" })).toThrow();
    });
    it("preserves saved configuration values requiring manual repair", async () => {
        const value = { ...configFixture, workers: -1, tls: { ...configFixture.tls, min_version: "saved-old-version" }, cert_cache: { ...configFixture.cert_cache, max_entries: 0.5 }, llm: { ...configFixture.llm, provider: "retired-provider", base_url: "saved-invalid-address", response_format: "retired-format" } };
        respond(value); expect(await getConfig()).toEqual(value);
    });
    it("keeps legacy anomaly numbers and null-list normalization while generating compatible fields", async () => {
        const value = { ...defaultCampaignConfig, anomaly: { ...defaultCampaignConfig.anomaly, latency_min_ms: -0.5, latency_min_delta_ms: 0.25, response_size_min_delta: 1.5, regex_patterns: null, diff_ignore_json_paths: null, status_code_whitelist: null } };
        respond(value);
        expect(await getCampaignConfig("c1")).toEqual({ ...value, anomaly: { ...value.anomaly, regex_patterns: undefined, diff_ignore_json_paths: undefined, status_code_whitelist: undefined } });
    });
    it("keeps crawler mode and counter rules separate from generated structural fields", async () => {
        const value = { id: "crawl-1", target_url: "https://example.test", mode: "http", status: "RUNNING", created_at: "2026-10-21T10:00:00Z", updated_at: "2026-10-21T10:00:00Z", recording_ids: null, partial: false, stats: { discovered: 1, visited: 0, requests: 0, recorded: 0, skipped: 0, errors: 0 }, future: true };
        respond(value); expect(await getCrawl("crawl-1")).toEqual(value);
        for (const patch of [{ mode: "unknown" }, { completed_at: "yesterday" }, { stats: { ...value.stats, discovered: -1 } }, { stats: { ...value.stats, requests: 0.5 } }]) {
            respond({ ...value, ...patch }); await expect(getCrawl("crawl-1")).rejects.toThrow("invalid crawl job");
        }
    });
    it("keeps historical finding labels, nil collections and unconsumed diagnostics compatible", async () => {
        const value = { ...findingFixture, severity: "historic-severity", owasp_category: "historic-category", mutation_ops: null, regex_patterns: 42, reproduce_runs: "opaque", llm_analysis: { ...analysisFixture, severity: "historic-severity" } };
        respond(value);
        expect(await getFinding(findingFixture.id)).toEqual({ ...value, mutation_ops: undefined });
        expect(value.mutation_ops).toBeNull();
    });
    it.each([undefined, null, []])("keeps compatible empty recording pages (%s)", async value => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(value === undefined ? new Response(null, { status: 204 }) : new Response(JSON.stringify(value), { status: 200 })));
        expect(await listRecordings()).toEqual([]);
    });
    it("accepts complete persisted finding and evidence responses", async () => {
        respond(findingFixture); expect(await getFinding(findingFixture.id)).toEqual(findingFixture);
        respond(evidenceFixture); expect(await getFindingEvidence(findingFixture.id)).toEqual(evidenceFixture);
    });
});


it.each([undefined, "a".repeat(64)])("preserves a valid optional config revision in the update acknowledgement (%s)", async (revision) => {
    const value = { ...campaignFixture, ...(revision ? { config_revision: revision } : {}) };
    respond(value);
    expect(await updateCampaign(campaignFixture.id, { name: "Saved" })).toEqual(value);
});
it.each([null, "", "bad", "A".repeat(64), "a".repeat(63), "a".repeat(65), 123])("rejects a malformed config revision in the update acknowledgement (%s)", async (revision) => {
    respond({ ...campaignFixture, config_revision: revision });
    await expect(updateCampaign(campaignFixture.id, { name: "Saved" })).rejects.toThrow("invalid campaign");
});
