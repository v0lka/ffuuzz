package db

import (
	"context"
	"database/sql"
	"errors"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"fmt"
	"github.com/lib/pq"
	"strings"
	"time"
)

// Only the latest revision's small public summary leaves the review projection.
// Notes, author names and prepared feature snapshots remain in review history.
const findingReviewProjection = `jsonb_strip_nulls(jsonb_build_object(
	'revision', review.revision, 'label', review.data->'label', 'priority', review.data->'priority'))`

const findingReviewJoin = ` LEFT JOIN LATERAL (
	SELECT revision, data->>'label' AS label, data->'priority' AS priority,
		jsonb_strip_nulls(jsonb_build_object('revision', revision, 'label', data->'label', 'priority', data->'priority')) AS summary
	FROM finding_reviews WHERE finding_id=f.id ORDER BY revision DESC LIMIT 1
) latest_review ON true`

// loadArtifactID returns the artifact ID for a finding, or empty string if none.
func (s *FindingStore) loadArtifactID(ctx context.Context, findingID string) (string, error) {
	// Match ArtifactStore's newest receipt, including ties and pending/failed states.
	var artifactID sql.NullString
	err := s.db.GetContext(ctx, &artifactID,
		`SELECT id FROM artifacts WHERE finding_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, findingID)
	// A failed lookup must remain distinguishable from an absent receipt.
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load finding artifact: %w", err)
	}
	return artifactID.String, nil
}

// batchLoadArtifactIDs fetches artifact IDs for multiple findings in a single query.
func (s *FindingStore) batchLoadArtifactIDs(ctx context.Context, findingIDs []string) (map[string]string, error) {
	if len(findingIDs) == 0 {
		return nil, nil
	}
	type row struct {
		FindingID  string `db:"finding_id"`
		ArtifactID string `db:"id"`
	}
	var rows []row
	// Select one newest receipt per finding without duplicating the finding page.
	err := s.db.SelectContext(ctx, &rows,
		`SELECT DISTINCT ON (finding_id) finding_id, id FROM artifacts WHERE finding_id = ANY($1)
		 ORDER BY finding_id, created_at DESC, id DESC`,
		pq.Array(findingIDs))
	if err != nil {
		return nil, fmt.Errorf("batch load artifact ids: %w", err)
	}
	m := make(map[string]string, len(rows))
	for _, r := range rows {
		m[r.FindingID] = r.ArtifactID
	}
	return m, nil
}

// GetByID returns a single finding by ID.
func (s *FindingStore) GetByID(ctx context.Context, id string) (_ *model.Finding, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row findingRow
	err := s.db.GetContext(ctx, &row,
		`SELECT id, campaign_id, type, status, signature, created_at, confirmed_at,
			method, endpoint, details, seed_recording_id, minimized,
			reproduce_status, reproduce_enqueued_at, reproduce_runs, reproduce_attempt_id, reproduce_result, run_id,
			mutation_type, mutation_payload, mutation_ops, regex_patterns,
			severity, owasp_category, group_id, reproducibility, llm_analysis,
			(SELECT `+findingReviewProjection+` FROM finding_reviews review
			 WHERE review.finding_id=findings.id ORDER BY review.revision DESC LIMIT 1) AS human_review
		 FROM findings WHERE id = $1`, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get finding: %w", err)
	}
	f := row.toModel(s.logger)
	f.HumanReview, err = row.reviewSummary()
	if err != nil {
		return nil, err
	}
	f.ArtifactID, err = s.loadArtifactID(ctx, id)
	if err != nil {
		return nil, err
	}

	return &f, nil
}

// findingsQuery builds dynamic SQL for listing findings with optional filters.
type findingsQuery struct {
	conditions []string
	args       []any
}

func newFindingsQuery() *findingsQuery {
	return &findingsQuery{}
}

// Number placeholders from bound arguments; callers supply only fixed SQL.
func (q *findingsQuery) add(condition string, value any) {
	q.args = append(q.args, value)
	q.conditions = append(q.conditions, fmt.Sprintf(condition, len(q.args)))
}

func (q *findingsQuery) withCampaign(id string) {
	if id != "" {
		q.add("f.campaign_id = $%d", id)
	}
}

func (q *findingsQuery) withType(t string) {
	if t != "" {
		q.add("f.type = $%d", t)
	}
}

func (q *findingsQuery) withStatus(s string) {
	if s != "" {
		q.add("f.status = $%d", s)
	}
}

func (q *findingsQuery) withReviewFilter(f contract.FindingReadFilter) {
	if f.Severity != "" {
		q.add("f.severity = $%d", f.Severity)
	}
	if f.ReviewLabel == "unreviewed" {
		q.conditions = append(q.conditions, "latest_review.revision IS NULL")
	} else if f.ReviewLabel != "" {
		q.add("latest_review.label = $%d", f.ReviewLabel)
	}
	if f.ReviewPriority == "unassigned" {
		q.conditions = append(q.conditions, "(latest_review.priority IS NULL OR latest_review.priority = 'null'::jsonb)")
	} else if f.ReviewPriority != "" {
		q.add("latest_review.priority = to_jsonb($%d::integer)", f.ReviewPriority)
	}
}

func (q *findingsQuery) withSince(t *time.Time) {
	if t != nil {
		q.add("f.created_at >= $%d", *t)
	}
}

func (q *findingsQuery) build(limit, offset int) (string, []any) {
	query := `SELECT f.id, f.campaign_id, f.type, f.status, f.signature, f.created_at, f.confirmed_at,
		f.method, f.endpoint, f.details, f.seed_recording_id, f.minimized,
		f.reproduce_status, f.reproduce_enqueued_at, f.reproduce_runs, f.reproduce_attempt_id, f.reproduce_result, f.run_id,
		f.mutation_type, f.mutation_payload, f.mutation_ops, f.regex_patterns,
		f.severity, f.owasp_category, f.group_id, f.reproducibility, f.llm_analysis,
		latest_review.summary AS human_review
		FROM findings f` + findingReviewJoin
	if len(q.conditions) > 0 {
		query += " WHERE " + strings.Join(q.conditions, " AND ")
	}
	// A unique tie-breaker keeps offset pages stable while the dataset is unchanged.
	query += fmt.Sprintf(" ORDER BY f.created_at DESC, f.id DESC LIMIT $%d OFFSET $%d", len(q.args)+1, len(q.args)+2)
	return query, append(append([]any(nil), q.args...), limit, offset)
}

// listFindings executes a findings query and batch-loads artifact IDs.
func (s *FindingStore) listFindings(ctx context.Context, query string, args []any) ([]model.Finding, error) {
	var rows []findingRow
	if err := s.readSelect(ctx, &rows, query, args...); err != nil {
		return nil, err
	}

	result := make([]model.Finding, len(rows))
	findingIDs := make([]string, len(rows))
	for i, r := range rows {
		result[i] = r.toModel(s.logger)
		review, err := r.reviewSummary()
		if err != nil {
			return nil, err
		}
		result[i].HumanReview = review
		findingIDs[i] = r.ID
	}

	artifactMap, err := s.batchLoadArtifactIDs(ctx, findingIDs)
	if err != nil {
		return nil, err
	}
	if artifactMap != nil {
		for i, f := range result {
			if aid, ok := artifactMap[f.ID]; ok {
				result[i].ArtifactID = aid
			}
		}
	}

	return result, nil
}

// ExistsBySignature checks if a finding with the given signature already exists in this campaign.
func (s *FindingStore) ExistsBySignature(ctx context.Context, campaignID, signature string) (_ bool, storageErr error) {
	defer
	// Keep arguments bound and let database/sql handle pooled statement reuse.
	normalizeStorageError(&storageErr)

	var exists bool
	err := s.signatureRead.get(ctx, &exists, campaignID, signature)
	if err != nil {
		return false, fmt.Errorf("check signature: %w", err)
	}
	return exists, nil
}

// ListAll returns findings across all campaigns with optional filters and pagination.
func (s *FindingStore) ListAll(ctx context.Context, campaignID, typeFilter, statusFilter string, since *time.Time, limit, offset int) (_ []model.Finding, storageErr error) {
	return s.ListFiltered(ctx, contract.FindingReadFilter{CampaignID: campaignID, Type: typeFilter, Status: statusFilter, Since: since}, limit, offset)
}

// ListFiltered applies formal and latest-review predicates to the complete set
// in the same SQL snapshot as pagination and its displayed review summaries.
func (s *FindingStore) ListFiltered(ctx context.Context, filter contract.FindingReadFilter, limit, offset int) (_ []model.Finding, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit <= 0 {
		limit = 50
	}

	q := newFindingsQuery()
	q.withCampaign(filter.CampaignID)
	q.withType(filter.Type)
	q.withStatus(filter.Status)
	q.withSince(filter.Since)
	q.withReviewFilter(filter)
	query, args := q.build(limit, offset)

	findings, err := s.listFindings(ctx, query, args)
	if err != nil {
		return nil, fmt.Errorf("list all findings: %w", err)
	}
	return findings, nil
}

// CountByType returns the number of findings grouped by type for a campaign.
func (s *FindingStore) CountByType(ctx context.Context, campaignID string) (_ map[model.FindingType]int, storageErr error) {
	defer normalizeStorageError(&storageErr)
	type row struct {
		Type  string `db:"type"`
		Count int    `db:"cnt"`
	}
	var rows []row
	err := s.readSelect(ctx, &rows,
		`SELECT type, COUNT(*) AS cnt FROM findings WHERE campaign_id = $1 GROUP BY type`,
		campaignID)
	if err != nil {
		return nil, fmt.Errorf("count findings by type: %w", err)
	}
	m := make(map[model.FindingType]int, len(rows))
	for _, r := range rows {
		m[model.FindingType(r.Type)] = r.Count
	}
	return m, nil
}
