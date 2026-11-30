package model

import (
	"encoding/json"
	"time"
)

// Training sources are explicit; model parameters never become formal evidence.
type MLTriageTrainingInput struct {
	TrainingCampaignIDs []string             `json:"training_campaign_ids,omitempty"`
	Config              *MLTriageTrainConfig `json:"config,omitempty"`
}

// Only summary metadata is exposed; serialized trees and weights stay private.
type MLTriageModelRecord struct {
	ID                  string          `json:"model_id"`
	CampaignID          string          `json:"campaign_id"`
	CreatedAt           time.Time       `json:"created_at"`
	ModelDigest         string          `json:"model_digest"`
	TrainingCampaignIDs []string        `json:"training_campaign_ids"`
	Summary             MLTriageSummary `json:"summary"`
}

// Clustering is opt-in and uses the server's configured local embedding model.
type MLTriageClusterConfig struct {
	Epsilon    float64 `json:"epsilon"`
	MinSamples int     `json:"min_samples"`
}

type MLTriageRunInput struct {
	ModelID    string                 `json:"model_id"`
	FindingIDs []string               `json:"finding_ids,omitempty"`
	Cluster    *MLTriageClusterConfig `json:"cluster,omitempty"`
}

// Each item identifies its own feature snapshot; absent scores remain absent.
type MLTriageRunItem struct {
	FindingID      string              `json:"finding_id"`
	InputSHA256    string              `json:"input_sha256,omitempty"`
	State          string              `json:"state"`
	ReasonCode     string              `json:"reason_code,omitempty"`
	Prediction     *MLTriagePrediction `json:"prediction,omitempty"`
	ClusterID      *int                `json:"cluster_id,omitempty"`
	ClusterCore    *bool               `json:"cluster_core,omitempty"`
	ClusterState   string              `json:"cluster_state"`
	ClusterReason  string              `json:"cluster_reason,omitempty"`
	TrainingMember bool                `json:"training_member"`
	Rank           *int                `json:"rank,omitempty"`
}

// Runs preserve advice without overwriting severity, status, labels or groups.
type MLTriageRun struct {
	ID                    string                 `json:"run_id"`
	CampaignID            string                 `json:"campaign_id"`
	ModelID               string                 `json:"model_id"`
	ModelDigest           string                 `json:"model_digest"`
	CreatedAt             time.Time              `json:"created_at"`
	Advisory              bool                   `json:"advisory"`
	Selected              int                    `json:"selected"`
	Scored                int                    `json:"scored"`
	Excluded              int                    `json:"excluded"`
	Status                string                 `json:"status"`
	InputSHA256           string                 `json:"input_sha256"`
	ClusteringState       string                 `json:"clustering_state"`
	ClusteringReason      string                 `json:"clustering_reason,omitempty"`
	ClusteringIdentity    *EmbeddingIdentity     `json:"clustering_identity,omitempty"`
	ClusteringInputSHA256 string                 `json:"clustering_input_sha256,omitempty"`
	ClusteringFindingIDs  []string               `json:"clustering_finding_ids,omitempty"`
	Clustering            *MLDBSCANResult        `json:"clustering,omitempty"`
	ClusterConfig         *MLTriageClusterConfig `json:"cluster_config,omitempty"`
	Limitations           []string               `json:"limitations"`
}

// Private storage contains bounded JSON and provenance, never executable blobs.
type MLTriageStoredModel struct {
	Record      MLTriageModelRecord
	ModelJSON   json.RawMessage
	SamplesJSON json.RawMessage
}
