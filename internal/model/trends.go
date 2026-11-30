package model

// ControlTrends describes operational degradation, never vulnerability confirmation.
type ControlTrends struct {
	Enabled       bool           `json:"enabled"`
	Method        string         `json:"method"`
	Alpha         float64        `json:"alpha"`
	Warmup        int            `json:"warmup"`
	Epoch         int            `json:"epoch"`
	Observations  int64          `json:"observations"`
	Ignored       int64          `json:"ignored"`
	DroppedScopes int64          `json:"dropped_scopes"`
	Signals       int64          `json:"signals"`
	Recoveries    int64          `json:"recoveries"`
	Scopes        []ControlTrend `json:"scopes"`
}

// Scope is an opaque digest; no URLs, credentials or response bytes are retained.
type ControlTrend struct {
	Scope          string  `json:"scope"`
	Samples        int64   `json:"samples"`
	Phase          string  `json:"phase"`
	BaselineMs     float64 `json:"baseline_ms"`
	BaselineStddev float64 `json:"baseline_stddev_ms"`
	BaselineErrors float64 `json:"baseline_error_rate"`
	LatencyEWMA    float64 `json:"latency_ewma_ms"`
	ErrorEWMA      float64 `json:"error_ewma"`
	LatencyLimit   float64 `json:"latency_limit_ms"`
	ErrorLimit     float64 `json:"error_limit"`
	LatencyActive  bool    `json:"latency_active"`
	ErrorsActive   bool    `json:"errors_active"`
}
