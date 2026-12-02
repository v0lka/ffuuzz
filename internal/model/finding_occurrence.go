package model

import "time"

// One observation links a deduplicated issue to the independent run that saw it.
type FindingOccurrence struct {
	RunID       string    `json:"run_id" db:"run_id"`
	CampaignID  string    `json:"campaign_id" db:"campaign_id"`
	FindingID   string    `json:"finding_id" db:"finding_id"`
	FirstSeenAt time.Time `json:"first_seen_at" db:"first_seen_at"`
}
