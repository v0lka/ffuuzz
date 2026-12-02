package model

import (
	"context"
	"time"
)

const CampaignRunConfigVersion = 1
const CampaignRunAlgorithmVersion = "http-scheduler/2"

// ResolveCampaignRunConfig freezes execution defaults without rewriting editable settings.
func ResolveCampaignRunConfig(config CampaignConfig) CampaignConfig {
	if config.Limits.Workers <= 0 {
		config.Limits.Workers = 4
	}
	return config
}

// CampaignRun keeps one immutable input snapshot and its own measured outcome.
// Private configuration is persisted separately and never marshaled into public views.
type CampaignRun struct {
	Build            *BuildInfo     `json:"build,omitempty"`
	SourceRunID      string         `json:"source_run_id,omitempty"`
	InputsRetained   bool           `json:"inputs_retained"`
	InputsExpireAt   *time.Time     `json:"inputs_expire_at,omitempty"`
	ID               string         `json:"id"`
	CampaignID       string         `json:"campaign_id"`
	Status           CampaignStatus `json:"status"`
	CreatedAt        time.Time      `json:"created_at"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty"`
	Seed             int64          `json:"seed,string"`
	ConfigVersion    int            `json:"config_version"`
	AlgorithmVersion string         `json:"algorithm_version"`
	CorpusSHA256     string         `json:"corpus_sha256,omitempty"`
	RecordingIDs     []string       `json:"recording_ids"`
	TestsDone        int            `json:"tests_done"`
	FindingsN        int            `json:"findings_total"`
	ObservedFindings int            `json:"observed_findings"`
	Execution        ExecutionStats `json:"execution"`
	CompletionReason string         `json:"completion_reason,omitempty"`
	Config           CampaignConfig `json:"-"`
}

// A private context key prevents unrelated execution metadata from colliding.
type acceptedRunIDKey struct{}

// WithCampaignRunID binds accepted preparation to its reserved execution identity.
func WithCampaignRunID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, acceptedRunIDKey{}, id)
}

// CampaignRunID is empty for direct engine callers without an accepted command.
func CampaignRunID(ctx context.Context) string {
	id, _ := ctx.Value(acceptedRunIDKey{}).(string)
	return id
}
