package db

import (
	"database/sql"
	"encoding/json"
	"ffuuzz/internal/model"
	"fmt"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
	"time"
)

// FindingStore provides PostgreSQL-backed persistence for fuzzing findings
// with flexible filtering and pagination.
type FindingStore struct {
	db     *sqlx.DB
	logger zerolog.Logger

	// Database factories replace the plain read with their shared prepared query.
	signatureRead readStatement
	router        *readRouter
}

// NewFindingStore creates a FindingStore backed by the given database connection.
func NewFindingStore(db *sqlx.DB, logger zerolog.Logger) *FindingStore {
	return &FindingStore{db: db, logger: logger, signatureRead: readStatement{db: db, query: findingSignatureQuery}}
}

type findingRow struct {
	RunID               sql.NullString `db:"run_id"`
	ID                  string         `db:"id"`
	CampaignID          string         `db:"campaign_id"`
	Type                string         `db:"type"`
	Status              string         `db:"status"`
	Signature           string         `db:"signature"`
	CreatedAt           time.Time      `db:"created_at"`
	ConfirmedAt         sql.NullTime   `db:"confirmed_at"`
	Method              string         `db:"method"`
	Endpoint            string         `db:"endpoint"`
	Details             []byte         `db:"details"`
	SeedRecordingID     sql.NullString `db:"seed_recording_id"`
	Minimized           bool           `db:"minimized"`
	ReproduceAttemptID  sql.NullString `db:"reproduce_attempt_id"`
	ReproduceResult     []byte         `db:"reproduce_result"`
	ReproduceStatus     sql.NullString `db:"reproduce_status"`
	ReproduceEnqueuedAt sql.NullTime   `db:"reproduce_enqueued_at"`
	ReproduceRuns       int            `db:"reproduce_runs"`
	MutationType        sql.NullString `db:"mutation_type"`
	MutationPayload     sql.NullString `db:"mutation_payload"`
	MutationOps         pq.StringArray `db:"mutation_ops"`
	RegexPatterns       pq.StringArray `db:"regex_patterns"`
	Severity            string         `db:"severity"`
	OWASPCategory       string         `db:"owasp_category"`
	GroupID             sql.NullString `db:"group_id"`
	Reproducibility     float64        `db:"reproducibility"`
	LLMAnalysis         []byte         `db:"llm_analysis"`
	HumanReview         []byte         `db:"human_review"`
}

func (r findingRow) reviewSummary() (*model.FindingReviewSummary, error) {
	if len(r.HumanReview) == 0 || string(r.HumanReview) == "null" {
		return nil, nil
	}
	var summary model.FindingReviewSummary
	if err := json.Unmarshal(r.HumanReview, &summary); err != nil {
		return nil, fmt.Errorf("decode latest human review: %w", err)
	}
	validLabel := summary.Label == "true_positive" || summary.Label == "false_positive" || summary.Label == "unknown"
	if summary.Revision < 1 || summary.Revision > 1000000000 || !validLabel ||
		(summary.Priority != nil && (*summary.Priority < 0 || *summary.Priority > 3 || summary.Label == "unknown")) {
		return nil, fmt.Errorf("invalid latest human review summary")
	}
	return &summary, nil
}

func (r findingRow) toModel(logger zerolog.Logger) model.Finding {
	f := model.Finding{RunID: r.RunID.String,
		ID:              r.ID,
		CampaignID:      r.CampaignID,
		Type:            model.FindingType(r.Type),
		Status:          model.FindingStatus(r.Status),
		Signature:       r.Signature,
		CreatedAt:       r.CreatedAt,
		Method:          r.Method,
		Endpoint:        r.Endpoint,
		Minimized:       r.Minimized,
		DetailsJSON:     r.Details,
		LLMAnalysisJSON: r.LLMAnalysis,
	}
	if r.ConfirmedAt.Valid {
		f.ConfirmedAt = &r.ConfirmedAt.Time
	}
	if r.SeedRecordingID.Valid {
		f.SeedRecordingID = r.SeedRecordingID.String
	}
	if r.ReproduceAttemptID.Valid {
		f.ReproduceAttemptID = r.ReproduceAttemptID.String
	}
	if len(r.ReproduceResult) > 0 {
		var result model.ReproductionResult
		if json.Unmarshal(r.ReproduceResult, &result) == nil {
			f.ReproduceResult = &result
		}
	}
	if r.ReproduceStatus.Valid {
		f.ReproduceStatus = r.ReproduceStatus.String
	}
	if r.ReproduceEnqueuedAt.Valid {
		f.ReproduceEnqueuedAt = &r.ReproduceEnqueuedAt.Time
	}
	f.ReproduceRuns = r.ReproduceRuns
	if r.MutationType.Valid {
		f.MutationType = r.MutationType.String
	}
	if r.MutationPayload.Valid {
		f.MutationPayload = r.MutationPayload.String
	}
	if len(r.MutationOps) > 0 {
		f.MutationOps = []string(r.MutationOps)
	}
	if len(r.RegexPatterns) > 0 {
		f.RegexPatterns = []string(r.RegexPatterns)
	}
	f.Severity = model.Severity(r.Severity)
	f.OWASPCategory = model.OWASPCategory(r.OWASPCategory)
	if r.GroupID.Valid {
		f.GroupID = &r.GroupID.String
	}
	f.Reproducibility = r.Reproducibility
	if len(r.Details) > 0 {
		if err := json.Unmarshal(r.Details, &f.Details); err != nil {
			logger.Warn().Err(err).Str("finding_id", r.ID).Msg("unmarshal finding details failed")
		}
	}
	if len(r.LLMAnalysis) > 0 {
		var a model.LLMAnalysis
		if err := json.Unmarshal(r.LLMAnalysis, &a); err != nil {
			logger.Warn().Err(err).Str("finding_id", r.ID).Msg("unmarshal llm analysis failed")
		} else {
			f.LLMAnalysis = &a
		}
	}
	return f
}
