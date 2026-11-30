package model

// ExecutionStats separates mutation generation, primary tasks and actual HTTP
// attempts. Error/sent counters can overlap: a written request may time out.
// These counters cover the campaign and its automatic controls/confirmation.
type ExecutionStats struct {
	ML                 *MLExecutionStats      `json:"ml,omitempty"`
	Trends             *ControlTrends         `json:"trends,omitempty"`
	Visualization      *CampaignVisualization `json:"visualization,omitempty"`
	StateExploration   StateExplorationStats  `json:"state_exploration"`
	Artifacts          ArtifactPipelineStats  `json:"artifacts"`
	Corpus             CorpusStats            `json:"corpus"`
	AdaptiveRate       AdaptiveRateStats      `json:"adaptive_rate"`
	Available          bool                   `json:"available"`
	TasksGenerated     int64                  `json:"tasks_generated"`
	TasksAttempted     int64                  `json:"tasks_attempted"`
	TasksCompleted     int64                  `json:"tasks_completed"`
	TasksFailed        int64                  `json:"tasks_failed"`
	TasksSkipped       int64                  `json:"tasks_skipped"`
	MutationAttempts   int64                  `json:"mutation_attempts"`
	MutationsApplied   int64                  `json:"mutations_applied"`
	MutationsSkipped   int64                  `json:"mutations_skipped"`
	MutationErrors     int64                  `json:"mutation_errors"`
	RequestsAttempted  int64                  `json:"requests_attempted"`
	RequestsSent       int64                  `json:"requests_sent"`
	ResponsesReceived  int64                  `json:"responses_received"`
	RequestErrors      int64                  `json:"request_errors"`
	RequestsUnsent     int64                  `json:"requests_unsent"`
	ResponseReadErrors int64                  `json:"response_read_errors"`
	RequestsRejected   int64                  `json:"requests_rejected"`
}

// CorpusStats counts logical snapshot/cache bytes, excluding mutation buffers,
// response bodies, dictionary/header data, index overhead and Go heap metadata.
type CorpusStats struct {
	Available       bool  `json:"available"`
	Closed          bool  `json:"closed"`
	Sessions        int   `json:"sessions"`
	Exchanges       int   `json:"exchanges"`
	SnapshotBytes   int64 `json:"snapshot_bytes"`
	CacheLimitBytes int64 `json:"cache_limit_bytes"`
	CachedBytes     int64 `json:"cached_bytes"`
	PeakCachedBytes int64 `json:"peak_cached_bytes"`
	CachedSessions  int   `json:"cached_sessions"`
	Loads           int64 `json:"loads"`
	CacheHits       int64 `json:"cache_hits"`
	Waits           int64 `json:"waits"`
}

// AdaptiveRateStats describes scheduling only. It does not classify findings.
// No target URL, response data or credentials are retained in these counters.
type AdaptiveRateStats struct {
	Enabled         bool    `json:"enabled"`
	CeilingRPS      float64 `json:"ceiling_rps"`
	CurrentRPS      float64 `json:"current_rps"`
	Reductions      int64   `json:"reductions"`
	Recoveries      int64   `json:"recoveries"`
	ControlSamples  int64   `json:"control_samples"`
	OverloadSignals int64   `json:"overload_signals"`
	LastReason      string  `json:"last_reason,omitempty"`
	PauseUntil      string  `json:"pause_until,omitempty"`
}
