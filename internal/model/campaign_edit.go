package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// CampaignEdit preserves the distinction between omitted and empty fields.
type CampaignEdit struct {
	Name                      *string         `json:"name,omitempty"`
	RecordingIDs              *[]string       `json:"recording_ids,omitempty"`
	Config                    *CampaignConfig `json:"config,omitempty"`
	ExpectedConfigRevision    *string         `json:"expected_config_revision,omitempty"`
	ExpectedRecordingRevision *string         `json:"expected_recording_revision,omitempty"`
}

// Revision identifies the settings shown to the editor independently of counters.
func (c CampaignConfig) Revision() (string, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// CampaignRecordingRevision identifies set membership, independent of display order.
func CampaignRecordingRevision(ids []string) string {
	if !slices.IsSorted(ids) {
		ids = slices.Clone(ids)
		slices.Sort(ids)
	}
	digest := sha256.New()
	for _, id := range ids {
		_, _ = digest.Write([]byte(id))
		_, _ = digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil))
}
