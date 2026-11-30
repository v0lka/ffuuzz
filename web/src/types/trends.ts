// Adaptive signals describe existing controls, independently of anomaly findings.
export interface ControlTrend {
    scope: string;
    samples: number;
    phase: "warming" | "monitoring" | "unavailable";
    baseline_ms: number;
    baseline_stddev_ms: number;
    baseline_error_rate: number;
    latency_ewma_ms: number;
    error_ewma: number;
    latency_limit_ms: number;
    error_limit: number;
    latency_active: boolean;
    errors_active: boolean;
}
export interface ControlTrends {
    enabled: boolean;
    method: "ewma";
    alpha: number;
    warmup: number;
    epoch: number;
    observations: number;
    ignored: number;
    dropped_scopes: number;
    signals: number;
    recoveries: number;
    scopes: ControlTrend[] | null;
}
