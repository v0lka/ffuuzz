package model

type MLIsolationCapability struct {
	Available            bool   `json:"available"`
	AlgorithmVersion     string `json:"algorithm_version"`
	FeatureSchemaVersion int    `json:"feature_schema_version"`
	MinSamples           int    `json:"min_samples"`
	MaxSamples           int    `json:"max_samples"`
	Trees                int    `json:"trees"`
	Subsample            int    `json:"subsample"`
}
type MLEmbeddingCapability struct {
	Provider    string `json:"provider"`
	Enabled     bool   `json:"enabled"`
	Available   bool   `json:"available"`
	State       string `json:"state"`
	ReasonCode  string `json:"reason_code,omitempty"`
	Model       string `json:"model,omitempty"`
	ModelDigest string `json:"model_digest,omitempty"`
	Dimension   int    `json:"dimension,omitempty"`
}
type MLCapabilityLimits struct {
	MaxBodyBytes           int `json:"max_body_bytes"`
	MaxBatch               int `json:"max_batch"`
	MaxCacheEntries        int `json:"max_cache_entries"`
	FitTimeoutSeconds      int `json:"fit_timeout_seconds"`
	ProviderTimeoutSeconds int `json:"provider_timeout_seconds"`
}
type MLCapabilities struct {
	Paused          bool                  `json:"paused,omitempty"`
	ReasonCode      string                `json:"reason_code,omitempty"`
	SchemaVersion   int                   `json:"schema_version"`
	Advisory        bool                  `json:"advisory"`
	IsolationForest MLIsolationCapability `json:"isolation_forest"`
	Embeddings      MLEmbeddingCapability `json:"embeddings"`
	Limits          MLCapabilityLimits    `json:"limits"`
}
