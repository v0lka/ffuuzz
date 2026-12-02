package operations

import (
	"context"
	"slices"
	"strings"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

type FindingFilter struct {
	CampaignID     string `json:"campaign_id,omitempty"`
	Type           string `json:"type,omitempty"`
	Status         string `json:"status,omitempty"`
	Since          string `json:"since,omitempty"`
	Severity       string `json:"severity,omitempty"`
	ReviewLabel    string `json:"review_label,omitempty"`
	ReviewPriority string `json:"review_priority,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Offset         int    `json:"offset,omitempty"`
}

// FilteredFindingStore keeps expanded read selections separate from legacy
// command/storage callers. An unsupported selection is never filtered in memory.
type FilteredFindingStore interface {
	ListFiltered(context.Context, contract.FindingReadFilter, int, int) ([]model.Finding, error)
}
type FindingPage struct {
	Findings   []model.Finding `json:"findings"`
	NextOffset *int            `json:"next_offset,omitempty"`
	Partial    bool            `json:"partial,omitempty"`
	Redacted   bool            `json:"redacted"`
}

// Keep accepted values and their diagnostic order in one place for all readers.
var findingTypes = []string{
	string(model.FindingIsolationForest), string(model.FindingEmbedding),
	string(model.FindingTimeout), string(model.FindingServerError),
	string(model.FindingLatencyRegression), string(model.FindingRegexMatch),
	string(model.FindingStatusCodeChange), string(model.FindingResponseSize),
	string(model.FindingHeaderChange), string(model.FindingResponseDiff),
	string(model.FindingConnectionError), string(model.FindingOpenRedirect), string(model.FindingReflection),
}

func normalizeFindingFilter(f FindingFilter) (FindingFilter, *time.Time, error) {
	if f.CampaignID != "" {
		// Storage and command locks receive the same canonical UUID spelling.
		id, err := NormalizeID(f.CampaignID)
		if err != nil {
			return f, nil, Fail("INVALID_CAMPAIGN_ID", "campaign_id must be a valid UUID", KindInvalid)
		}
		f.CampaignID = id
	}
	var err error
	f.Limit, err = normalizePage(f.Limit, f.Offset)
	if err != nil {
		return f, nil, err
	}
	if f.Type != "" && !slices.Contains(findingTypes, f.Type) {
		return f, nil, Fail("INVALID_TYPE", "type must be one of: "+strings.Join(findingTypes, ", "), KindInvalid)
	}
	if f.Status != "" && f.Status != string(model.FindingConfirmed) && f.Status != string(model.FindingUnconfirmed) {
		return f, nil, Fail("INVALID_STATUS", "status must be one of: UNCONFIRMED, CONFIRMED", KindInvalid)
	}
	if f.Severity != "" && !slices.Contains([]string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"}, f.Severity) {
		return f, nil, Fail("INVALID_SEVERITY", "severity must be one of: CRITICAL, HIGH, MEDIUM, LOW, INFO", KindInvalid)
	}
	if f.ReviewLabel != "" && !slices.Contains([]string{"true_positive", "false_positive", "unknown", "unreviewed"}, f.ReviewLabel) {
		return f, nil, Fail("INVALID_REVIEW_LABEL", "review_label must be true_positive, false_positive, unknown or unreviewed", KindInvalid)
	}
	if f.ReviewPriority != "" && !slices.Contains([]string{"0", "1", "2", "3", "unassigned"}, f.ReviewPriority) {
		return f, nil, Fail("INVALID_REVIEW_PRIORITY", "review_priority must be 0, 1, 2, 3 or unassigned", KindInvalid)
	}
	var since *time.Time
	if f.Since != "" {
		t, err := time.Parse(time.RFC3339, f.Since)
		if err != nil {
			return f, nil, Fail("INVALID_SINCE", "invalid since parameter: expected RFC3339 format", KindInvalid)
		}
		since = &t
	}
	return f, since, nil
}

// NormalizeFilter retains the established preview/export diagnostics around the
// same rules used by complete local queries.
func NormalizeFilter(f FindingFilter) (FindingFilter, *time.Time, error) {
	f, since, err := normalizeFindingFilter(f)
	if err == nil {
		return f, since, nil
	}
	e := PublicError(err)
	switch e.Code {
	case "INVALID_CAMPAIGN_ID":
		return f, nil, Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
	case "INVALID_TYPE":
		return f, nil, Fail(e.Code, "unknown finding type", KindInvalid)
	case "INVALID_STATUS":
		return f, nil, Fail(e.Code, "unknown finding status", KindInvalid)
	case "INVALID_SINCE":
		return f, nil, Fail(e.Code, "since must be RFC3339", KindInvalid)
	}
	return f, nil, err
}

// QueryFindings supplies full local data; model-facing ListFindings additionally
// redacts fields, caps output bytes and requests a lookahead row.
func (s *FindingService) QueryFindings(ctx context.Context, f FindingFilter) ([]model.Finding, error) {
	f, since, err := normalizeFindingFilter(f)
	if err != nil {
		return nil, err
	}
	return s.queryFindings(ctx, f, since, f.Limit)
}

func (s *FindingService) queryFindings(ctx context.Context, f FindingFilter, since *time.Time, limit int) ([]model.Finding, error) {
	if s.cfg.Findings == nil {
		return nil, Fail("UNAVAILABLE", "finding storage unavailable", KindUnavailable)
	}
	if store, ok := s.cfg.Findings.(FilteredFindingStore); ok {
		return store.ListFiltered(ctx, contract.FindingReadFilter{
			CampaignID: f.CampaignID, Type: f.Type, Status: f.Status, Since: since,
			Severity: f.Severity, ReviewLabel: f.ReviewLabel, ReviewPriority: f.ReviewPriority,
		}, limit, f.Offset)
	}
	if f.Severity != "" || f.ReviewLabel != "" || f.ReviewPriority != "" {
		return nil, Fail("UNAVAILABLE", "filtered finding storage unavailable", KindUnavailable)
	}
	return s.cfg.Findings.ListAll(ctx, f.CampaignID, f.Type, f.Status, since, limit, f.Offset)
}
