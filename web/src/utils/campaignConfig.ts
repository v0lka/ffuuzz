import type { CampaignConfig, RecordingSession } from "@/types/api";
import { targetOrigin } from "./target";

export const defaultCampaignConfig: CampaignConfig = {
    target: {},
    limits: { workers: 8, rps: 50, max_tests: 1000, duration_sec: 0, req_timeout_ms: 3000 },
    mutations: {
        path_query: true,
        headers: true,
        json_body: true,
        params: true,
        primitive_body: false,
        sequence: false,
        intensity: 0.6,
    },
    anomaly: {
        detect_5xx: true,
        latency_multiplier: 3,
        regex_patterns: [],
        detect_status_code_changes: false,
        detect_response_size: false,
        detect_header_changes: false,
        detect_diff: false,
        detect_connection_resets: false,
        detect_redirects: false,
        detect_reflections: false,
    },
    triage: { confirm_runs: 3, enable_minimization: true },
    reproducibility: { retain_inputs: false },
};

export function recordingOrigin(recording?: RecordingSession): string {
    return recording ? targetOrigin(recording.target) : "";
}

// Display order does not change the set of selected recordings.
export function sameRecordingSelection(left: string[], right: string[]): boolean {
    if (left.length !== right.length) return false;
    const ids = new Set(right);
    return left.every((id) => ids.has(id));
}

export function withRegexPatterns(config: CampaignConfig, text: string): CampaignConfig {
    return {
        ...config,
        anomaly: {
            ...config.anomaly,
            regex_patterns: text
                .split("\n")
                .map((line) => line.trim())
                .filter(Boolean),
        },
    };
}

// Preview-only redaction never changes the config sent to validation or creation.
export function redactCampaignReview(config: CampaignConfig): unknown {
    const hiddenKeys =
        /password|secret|token|api_?key|authorization|cookie|auth_hmac_key|auth_confusion_key|header_.*dictionary|grammar_bnf|regex_patterns|reflection_marker|extraction_rules/i;
    const visit = (value: unknown, key = ""): unknown => {
        if (value == null) return value;
        if (hiddenKeys.test(key) && typeof value !== "boolean") return "[hidden]";
        if (key === "base_url" && typeof value === "string") {
            try {
                const url = new URL(value);
                if (!url.username && !url.password && !url.search && !url.hash) return value;
                if (url.username || url.password) {
                    url.username = "hidden";
                    url.password = "hidden";
                }
                for (const name of [...url.searchParams.keys()]) url.searchParams.set(name, "[hidden]");
                url.hash = "";
                return url.toString();
            } catch {
                return "[hidden URL]";
            }
        }
        if (Array.isArray(value)) return value.map((item) => visit(item, key));
        if (typeof value === "object")
            return Object.fromEntries(Object.entries(value).map(([name, item]) => [name, visit(item, name)]));
        if (
            typeof value === "string" &&
            !key.endsWith("_operators") &&
            !["method", "path", "grammar_start"].includes(key)
        )
            return "[hidden]";
        return value;
    };
    return visit(config);
}
