package model

import "errors"

var (
	ErrNoMatchingRecordings      = errors.New("no recordings match the filter")
	ErrNoCampaignRecordings      = errors.New("campaign has no selected recordings")
	ErrCampaignNotFound          = errors.New("campaign not found")
	ErrCampaignNotEditable       = errors.New("campaign no longer accepts changes")
	ErrCampaignConfigChanged     = errors.New("campaign configuration changed")
	ErrCampaignRecordingsChanged = errors.New("campaign recording selection changed")
)
