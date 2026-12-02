// Package controlapi defines public control-plane views independently of database rows.
package controlapi

import (
	"time"

	"ffuuzz/internal/model"
)

// CampaignView deliberately excludes private execution inputs and storage counters.
type CampaignView struct {
	ConfigRevision    string                  `json:"config_revision,omitempty"`
	ActiveRunID       string                  `json:"active_run_id,omitempty"`
	RecordingRevision string                  `json:"recording_revision,omitempty"`
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	Status            model.CampaignStatus    `json:"status"`
	CreatedAt         time.Time               `json:"created_at"`
	UpdatedAt         time.Time               `json:"updated_at"`
	StartedAt         *time.Time              `json:"started_at,omitempty"`
	FinishedAt        *time.Time              `json:"finished_at,omitempty"`
	RecordingIDs      []string                `json:"recording_ids,omitempty"`
	Progress          *model.CampaignProgress `json:"progress,omitempty"`
	Execution         model.ExecutionStats    `json:"execution"`
}

// CampaignConfigView includes the revision of the same settings shown to the editor.
type CampaignConfigView struct {
	model.CampaignConfig
	ConfigRevision string `json:"config_revision"`
}

// Config masks editor secrets without modifying the private execution settings.
func Config(config model.CampaignConfig, revision string) CampaignConfigView {
	if config.Mutations.AuthHMACKey != "" {
		config.Mutations.AuthHMACKey = model.MaskedSecretValue
	}
	if config.Mutations.AuthConfusionKey != "" {
		config.Mutations.AuthConfusionKey = model.MaskedSecretValue
	}
	return CampaignConfigView{CampaignConfig: config, ConfigRevision: revision}
}

func Campaign(c *model.Campaign) *CampaignView {
	if c == nil {
		return nil
	}
	return &CampaignView{ActiveRunID: c.ActiveRunID, RecordingRevision: model.CampaignRecordingRevision(c.RecordingIDs), ID: c.ID, Name: c.Name, Status: c.Status, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, StartedAt: c.StartedAt, FinishedAt: c.FinishedAt, RecordingIDs: c.RecordingIDs, Progress: c.Progress, Execution: c.Execution}
}

// CampaignEdit includes a revision only for the configuration written by this
// successful edit. The caller supplies its committed result, never a later read.
func CampaignEdit(c *model.Campaign, configWritten bool) (*CampaignView, error) {
	view := Campaign(c)
	if view == nil || !configWritten {
		return view, nil
	}
	revision, err := c.Config.Revision()
	if err != nil {
		return nil, err
	}
	view.ConfigRevision = revision
	return view, nil
}
