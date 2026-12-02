package model

import "time"

// AsOf makes an optional precomputed summary's freshness visible to clients.
type DashboardSummary struct {
	Recordings      int64     `json:"recordings" db:"recordings"`
	Campaigns       int64     `json:"campaigns" db:"campaigns"`
	ActiveCampaigns int64     `json:"active_campaigns" db:"active_campaigns"`
	Findings        int64     `json:"findings" db:"findings"`
	AsOf            time.Time `json:"as_of" db:"as_of"`
	Source          string    `json:"source"`
}
