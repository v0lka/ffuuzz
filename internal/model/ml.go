package model

import (
	"fmt"
	"math"
	"time"
)

type IsolationConfig struct {
	Enabled         bool    `json:"enabled"`
	TrainingSamples int     `json:"training_samples,omitempty"`
	Threshold       float64 `json:"threshold,omitempty"`
	Seed            *int64  `json:"seed,omitempty"`
}
type EmbeddingDetectorConfig struct {
	Enabled   bool    `json:"enabled"`
	Threshold float64 `json:"threshold,omitempty"`
}
type MLConfig struct {
	IsolationForest    IsolationConfig         `json:"isolation_forest"`
	Embeddings         EmbeddingDetectorConfig `json:"embeddings"`
	MaxControlRequests int                     `json:"max_control_requests,omitempty"`
}

func (c MLConfig) Enabled() bool {
	return c.IsolationForest.Enabled || c.Embeddings.Enabled
}

// ResolveMLConfig supplies deterministic defaults without enabling any detector.
func ResolveMLConfig(c MLConfig) (MLConfig, error) {
	if c.IsolationForest.TrainingSamples == 0 {
		c.IsolationForest.TrainingSamples = 64
	}

	if c.IsolationForest.Threshold == 0 {
		c.IsolationForest.Threshold = .65
	}

	if c.IsolationForest.Seed == nil {
		seed := int64(42)
		c.IsolationForest.Seed = &seed
	}

	if c.Embeddings.Threshold == 0 {
		c.Embeddings.Threshold = .25
	}

	if c.MaxControlRequests == 0 {
		c.MaxControlRequests = 4096
	}

	i, e := c.IsolationForest, c.Embeddings

	if i.TrainingSamples < 32 || i.TrainingSamples > 128 || *i.Seed < 0 || *i.Seed > 2147483647 || !finiteRange(i.Threshold, .5, .95) || !finiteRange(e.Threshold, .05, 1.5) || c.MaxControlRequests < 32 || c.MaxControlRequests > 100000 {
		return c, fmt.Errorf("invalid ML limits, thresholds or seed")
	}

	return c, nil
}
func finiteRange(x, lo, hi float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0) && x >= lo && x <= hi
}

type EmbeddingIdentity struct {
	Model     string `json:"model"`
	Digest    string `json:"model_digest"`
	Dimension int    `json:"dimension"`
}

// MLScore contains numeric advisory provenance, never raw text or vector values.
type MLScore struct {
	Detector             string    `json:"detector"`
	State                string    `json:"state"`
	ReasonCode           string    `json:"reason_code,omitempty"`
	Score                *float64  `json:"score,omitempty"`
	Threshold            float64   `json:"threshold"`
	AlgorithmVersion     string    `json:"algorithm_version"`
	FeatureSchemaVersion int       `json:"feature_schema_version"`
	Seed                 int64     `json:"seed"`
	Samples              int       `json:"samples"`
	ScopeSHA256          string    `json:"scope_sha256"`
	InputSHA256          string    `json:"input_sha256"`
	MeasuredAt           time.Time `json:"measured_at"`
	ExpiresAt            time.Time `json:"expires_at"`
	Model                string    `json:"model,omitempty"`
	ModelDigest          string    `json:"model_digest,omitempty"`
	Dimension            int       `json:"dimension,omitempty"`
	Limitations          []string  `json:"limitations"`
}

// Private replay inputs are removed from all safe artifact projections.
type MLCriterion struct {
	Config        MLConfig         `json:"config"`
	Control       RecordingSession `json:"control"`
	ControlIndex  int              `json:"control_index"`
	Rules         []ExtractionRule `json:"rules,omitempty"`
	StopRedirect  bool             `json:"stop_redirect"`
	MaxAgeSeconds int              `json:"max_age_seconds"`
	Score         MLScore          `json:"score"`
}
type MLDetectorStats struct {
	Evaluated      int64            `json:"evaluated"`
	Anomalies      int64            `json:"anomalies"`
	States         map[string]int64 `json:"states"`
	LastState      string           `json:"last_state"`
	LastReasonCode string           `json:"last_reason_code,omitempty"`
}
type MLExecutionStats struct {
	Enabled         bool            `json:"enabled"`
	ControlRequests int64           `json:"control_requests"`
	CacheHits       int64           `json:"cache_hits"`
	Fits            int64           `json:"fits"`
	IsolationForest MLDetectorStats `json:"isolation_forest"`
	Embeddings      MLDetectorStats `json:"embeddings"`
}
