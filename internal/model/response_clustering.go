package model

import "time"

// ResponseClusterInput selects a bounded, local analysis of archived responses.
type ResponseClusterInput struct {
	FindingIDs []string `json:"finding_ids,omitempty"`
	Clusters   int      `json:"clusters,omitempty"`
	Seed       *int64   `json:"seed,omitempty"`
}

// ResponseClusterItem never contains body text, tokens, URLs or centroid terms.
type ResponseClusterItem struct {
	FindingID      string   `json:"finding_id"`
	State          string   `json:"state"`
	ReasonCode     string   `json:"reason_code,omitempty"`
	ArtifactID     string   `json:"artifact_id,omitempty"`
	ArtifactSHA256 string   `json:"artifact_sha256,omitempty"`
	Source         string   `json:"source,omitempty"`
	ExchangeIndex  *int     `json:"exchange_index,omitempty"`
	CapturedBytes  int      `json:"captured_bytes"`
	ClusterID      *int     `json:"cluster_id,omitempty"`
	Distance       *float64 `json:"distance,omitempty"`
}

type ResponseCluster struct {
	ClusterID int     `json:"cluster_id"`
	Size      int     `json:"size"`
	Share     float64 `json:"share"`
}

type ResponseClusterLimits struct {
	MaxFindings      int `json:"max_findings"`
	MaxBodyBytes     int `json:"max_body_bytes"`
	MaxArtifactBytes int `json:"max_artifact_bytes"`
	MaxReadBytes     int `json:"max_read_bytes"`
	MaxTerms         int `json:"max_terms"`
	MaxTokens        int `json:"max_tokens_per_body"`
	MaxIterations    int `json:"max_iterations"`
	TimeoutSeconds   int `json:"timeout_seconds"`
}

// Runs are immutable advisory snapshots; rarity is not a vulnerability verdict.
type ResponseClusterRun struct {
	ID                string                `json:"run_id"`
	CampaignID        string                `json:"campaign_id"`
	SchemaVersion     int                   `json:"schema_version"`
	AlgorithmVersion  string                `json:"algorithm_version"`
	TokenizerVersion  string                `json:"tokenizer_version"`
	SourceKind        string                `json:"source_kind"`
	Seed              int64                 `json:"seed"`
	RequestedClusters int                   `json:"requested_clusters"`
	EffectiveClusters int                   `json:"effective_clusters"`
	Iterations        int                   `json:"iterations"`
	Status            string                `json:"status"`
	CreatedAt         time.Time             `json:"created_at"`
	InputSHA256       string                `json:"input_sha256"`
	Selected          int                   `json:"selected"`
	Clustered         int                   `json:"clustered"`
	Excluded          int                   `json:"excluded"`
	VocabularySize    int                   `json:"vocabulary_size"`
	VocabularyLimited bool                  `json:"vocabulary_limited"`
	Limitations       []string              `json:"limitations"`
	Limits            ResponseClusterLimits `json:"limits"`
	Clusters          []ResponseCluster     `json:"clusters"`
}
