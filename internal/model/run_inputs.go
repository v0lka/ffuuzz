package model

import (
	"encoding/json"
	"errors"
	"time"
)

const CampaignRunInputVersion = 1

var ErrRunInputsUnavailable = errors.New("retained run inputs are unavailable")
var ErrIncompatibleRun = errors.New("retained run version is incompatible")

// Retention is opt-in because immutable inputs can contain live credentials.
type RunInputRetention struct {
	RetainInputs   bool `json:"retain_inputs"`
	RetentionHours int  `json:"retention_hours,omitempty"`
}

func (r RunInputRetention) Duration() (time.Duration, error) {
	if !r.RetainInputs {
		if r.RetentionHours != 0 {
			return 0, errors.New("input retention hours require retain_inputs")
		}
		return 0, nil
	}
	hours := r.RetentionHours
	if hours == 0 {
		hours = 24
	}
	if hours < 1 || hours > 168 {
		return 0, errors.New("input retention must be between 1 and 168 hours")
	}
	return time.Duration(hours) * time.Hour, nil
}

// Private storage contract: transport adapters never marshal this value.
type CampaignRunInputs struct {
	Run       CampaignRun     `json:"-"`
	Version   int             `json:"-"`
	ExpiresAt time.Time       `json:"-"`
	Plan      json.RawMessage `json:"-"`
}
