package contract

import "time"

// FindingReadFilter describes a validated selection over the complete saved set.
// Pagination is applied by storage after all selection predicates.
type FindingReadFilter struct {
	CampaignID     string
	Type           string
	Status         string
	Severity       string
	ReviewLabel    string
	ReviewPriority string
	Since          *time.Time
}
