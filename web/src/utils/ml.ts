import type { FindingType } from "@/types/api";
import type { CampaignMLConfig, MLCapabilities } from "@/types/ml";

export const defaultMLConfig = {
    isolation_forest: { enabled: false, training_samples: 64, threshold: 0.65, seed: 42 },
    embeddings: { enabled: false, threshold: 0.25 },
    max_control_requests: 4096,
};

// Missing settings use defaults; explicit zero remains visible for draft validation.
export function resolveMLConfig(config?: CampaignMLConfig) {
    return {
        ...config,
        isolation_forest: {
            ...config?.isolation_forest,
            enabled: config?.isolation_forest?.enabled ?? false,
            training_samples: config?.isolation_forest?.training_samples ?? 64,
            threshold: config?.isolation_forest?.threshold ?? 0.65,
            seed: config?.isolation_forest?.seed ?? 42,
        },
        embeddings: {
            ...config?.embeddings,
            enabled: config?.embeddings?.enabled ?? false,
            threshold: config?.embeddings?.threshold ?? 0.25,
        },
        max_control_requests: config?.max_control_requests ?? 4096,
    };
}

// Check drafts without resolving zero or NaN input into a valid default.
export function mlConfigError(config?: CampaignMLConfig): string | null {
    const range = (value: number | undefined, min: number, max: number, integer = false) =>
        value === undefined ||
        (Number.isFinite(value) && value >= min && value <= max && (!integer || Number.isInteger(value)));
    if (config?.isolation_forest?.enabled) {
        const c = config.isolation_forest;
        if (!range(c.training_samples, 32, 128, true))
            return "Isolation Forest training samples must be an integer from 32 to 128.";
        if (!range(c.threshold, 0.5, 0.95)) return "Isolation Forest threshold must be from 0.5 to 0.95.";
        if (!range(c.seed, 0, 2147483647, true))
            return "Isolation Forest seed must be an integer from 0 to 2147483647.";
    }
    if (config?.embeddings?.enabled && !range(config.embeddings.threshold, 0.05, 1.5))
        return "Embedding distance threshold must be from 0.05 to 1.5.";
    if (
        (config?.isolation_forest?.enabled || config?.embeddings?.enabled) &&
        !range(config.max_control_requests, 32, 100000, true)
    )
        return "ML control request budget must be an integer from 32 to 100000.";
    return null;
}

export const isMLFinding = (type: FindingType) => type === "ISOLATION_FOREST_ANOMALY" || type === "EMBEDDING_ANOMALY";
export function canReproduceFinding(type: FindingType, capabilities?: MLCapabilities) {
    if (!isMLFinding(type)) return true;
    if (!capabilities || capabilities.paused) return false;
    return type === "EMBEDDING_ANOMALY" ? capabilities.embeddings.available : capabilities.isolation_forest.available;
}
export const mlAdvisory =
    "ML anomalies are advisory observations, not vulnerability verdicts. Quality on real labeled findings is unverified.";
export const mlReproduction =
    "For ML findings, reproduction CONFIRMED means the observation was reproduced. It does not confirm a vulnerability or change the formal UNCONFIRMED status.";

const states: Record<string, string> = {
    paused: "Paused",
    disabled: "Disabled",
    ready: "Ready",
    missing: "Baseline missing",
    insufficient_data: "Insufficient baseline data",
    degenerate: "Baseline lacks variation",
    truncated: "Incomplete response",
    unsupported: "Unsupported input",
    unavailable: "Unavailable",
    expired: "Baseline expired",
    budget_exhausted: "Control budget exhausted",
};
export const mlStateLabel = (state: string): string =>
    Object.prototype.hasOwnProperty.call(states, state) ? (states[state] ?? state) : state || "No state reported";

// Public reason codes have stable explanations; unknown codes remain escaped text.
const reasons: Record<string, string> = {
    ML_PAUSED: "ML is paused. Historical observations remain available.",
    INSUFFICIENT_CONTROLS: "Not enough healthy control samples to train a baseline.",
    UNHEALTHY_CONTROL: "A control response was unhealthy; no healthy baseline could be established.",
    CONSTANT_FEATURES: "Control response features lack variation; Isolation Forest cannot train.",
    IFOREST_FIT_UNAVAILABLE: "Isolation Forest training did not complete successfully.",
    INVALID_FEATURES: "Response features could not be scored.",
    BASELINE_EXPIRED: "The baseline expired; a fresh baseline is required.",
    SEQUENCE_CONTEXT: "Sequence permutations are unsupported by ML detectors.",
    ML_CONTROL_BUDGET: "The additional clean control request budget is exhausted.",
    ML_CONTROLS_UNAVAILABLE: "Fresh clean control responses could not be collected.",
    ML_CONTROL_INPUT: "The control request context is unsupported.",
    ML_SCOPE_INVALID: "The baseline scope could not be established.",
    ML_TIMEOUT: "The ML evaluation timed out.",
    EMBEDDINGS_CONFIG_INVALID: "The administrator must configure the local embedding provider on the server.",
    EMBEDDING_AUTH_FAILED: "The embedding provider rejected authentication. Check its connection settings.",
    EMBEDDING_RATE_LIMITED: "The embedding provider is busy. Try again later.",
    EMBEDDING_MODEL_UNAVAILABLE: "The configured embedding model is unavailable on the server.",
    EMBEDDING_PROVIDER_UNAVAILABLE: "The local embedding model is unavailable.",
    EMBEDDING_MODEL_NOT_PREPARED: "Prepare the local Qwen embedding model in Settings.",
    EMBEDDING_PLATFORM_UNSUPPORTED: "Managed embeddings require macOS with Apple Silicon.",
    EMBEDDING_CACHE_NOT_PRIVATE: "Restrict the local model cache to your user account, then try again.",
    EMBEDDING_INTEGRITY_FAILED:
        "Local model or engine files failed verification. Prepare the reviewed assets again in Settings.",
    EMBEDDING_ENGINE_FAILED:
        "The local embedding engine could not start or exited unexpectedly. Check its status in Settings.",
    EMBEDDING_MODEL_MISSING: "The configured local embedding model is missing.",
    EMBEDDING_MODEL_MISMATCH: "The installed model does not match its pinned identity or dimensions.",
    EMBEDDING_TIMEOUT: "The embedding provider timed out.",
    EMBEDDING_BASELINE_INVALID: "The embedding baseline could not be formed.",
    EMBEDDING_BODY_LIMIT: "The response exceeds the embedding body limit.",
    EMBEDDING_INPUT_LIMIT: "The embedding input exceeds a supported limit.",
    EMBEDDING_RESPONSE_INVALID: "The embedding provider returned an invalid response.",
    EMBEDDING_VECTOR_INVALID: "The embedding provider returned invalid vectors; no score is available.",
    EMBEDDING_RESPONSE_LIMIT: "The embedding provider response exceeds the supported size.",
    INCOMPLETE_RESPONSE: "The response was incomplete; no score is available.",
    BODY_MISSING: "A response body is required for embedding scoring.",
    NON_TEXT_BODY: "This response body is not supported text.",
    NON_UTF8_CHARSET: "The response character encoding is unsupported.",
    ENCODED_BODY: "The encoded response body is unsupported.",
    CAPABILITY_CHECK_IN_PROGRESS: "Another availability check is in progress. Check again explicitly.",
};
export const mlReasonLabel = (code: string) =>
    Object.prototype.hasOwnProperty.call(reasons, code) ? `${reasons[code]} (${code})` : code;
