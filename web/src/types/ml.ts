import type * as ControlAPI from "./control-api.generated";

// Optional settings keep campaigns saved before ML support editable.
export interface CampaignMLConfig {
    isolation_forest?: { enabled?: boolean; training_samples?: number; threshold?: number; seed?: number };
    embeddings?: { enabled?: boolean; threshold?: number };
    max_control_requests?: number;
}

export type MLDetectorStats = ControlAPI.MLDetectorStats;
export type MLExecutionStats = ControlAPI.MLExecutionStats;

// The UI supports the existing detectors and presents nil limitations as empty.
export type MLScoreView = Omit<ControlAPI.MLScore, "detector" | "limitations"> & {
    detector: "isolation_forest" | "embeddings";
    limitations: string[];
};
export type MLScore = MLScoreView;

export interface MLCapabilities {
    paused?: boolean;
    reason_code?: string;
    schema_version: 1;
    advisory: true;
    isolation_forest: {
        available: boolean;
        algorithm_version: string;
        feature_schema_version: number;
        min_samples: number;
        max_samples: number;
        trees: number;
        subsample: number;
    };
    embeddings: {
        provider: string;
        enabled: boolean;
        available: boolean;
        state: "disabled" | "ready" | "unavailable" | "paused";
        reason_code?: string;
        model?: string;
        model_digest?: string;
        dimension?: number;
    };
    limits: {
        max_body_bytes: number;
        max_batch: number;
        max_cache_entries: number;
        fit_timeout_seconds: number;
        provider_timeout_seconds: number;
    };
}
