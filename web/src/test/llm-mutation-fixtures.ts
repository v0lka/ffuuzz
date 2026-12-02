import type { CampaignConfig, LLMBackend, MutationCatalog, RecordingSession } from "@/types/api";

// Inert metadata and seeds keep frontend checks independent of any real provider.
export const llmBackendFixtures: LLMBackend[] = [
    { id: "default", provider: "openai", model: "openai/gpt-oss-20b", enabled: false },
    { id: "local-json", provider: "openai", model: "fixture-model", enabled: true },
    { id: "disabled-profile", provider: "openai", model: "fixture-disabled", enabled: false },
];
export const llmMutationCatalog: MutationCatalog = { categories: [
    { id: "llm", label: "LLM mutations", enabled_field: "llm.enabled", default_operators: ["json_string"], operators: [{ name: "json_string" }] },
] };
export const llmMutationSeed: RecordingSession = {
    id: "50000000-0000-4000-8000-000000000001", created_at: "2026-10-18T00:00:00Z", schema_version: 1, kind: "scenario", source: "json",
    target: { scheme: "https", host: "target.example.test", port: 443, path: "/" },
};
export const llmMutationCampaignConfig: CampaignConfig = {
    target: { base_url: "https://target.example.test:443" },
    limits: { workers: 2, rps: 5, max_tests: 100, duration_sec: 0, req_timeout_ms: 3000 },
    mutations: { path_query: true, headers: true, json_body: true, params: true, primitive_body: false, sequence: false, intensity: .6 },
    anomaly: { detect_5xx: true, latency_multiplier: 3, regex_patterns: [], detect_status_code_changes: false, detect_response_size: false, detect_header_changes: false, detect_diff: false, detect_connection_resets: false, detect_redirects: false, detect_reflections: false },
    triage: { confirm_runs: 3, enable_minimization: true },
};
