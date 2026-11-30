package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jmoiron/sqlx"
	"slices"
	"strings"
	"time"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// Bound SQL parameters and retained encoded data independently of worker count.
const maxFindingBatch = 16
const maxFindingBatchBytes = 16 << 20

// CreateBatchWithArtifacts acknowledges each finding only after durable commit.
// Duplicate signatures are isolated; any SQL failure rolls back all new pairs.
func (s *FindingStore) CreateBatchWithArtifacts(ctx context.Context, findings []model.Finding, artifacts []model.Artifact) []error {
	results := make([]error, len(findings))
	commitStarted := false
	setError := func(err error) []error {
		normalizeStorageError(&err)
		if !commitStarted {
			err = errors.Join(model.ErrFindingRejected, err)
		}
		for i := range results {
			if results[i] == nil {
				results[i] = err
			}
		}
		return results
	}
	if len(findings) > maxFindingBatch || len(findings) != len(artifacts) {
		return setError(fmt.Errorf("invalid finding batch size"))
	}
	if len(findings) == 0 {
		return results
	}

	// Encode once and keep malformed findings out of the shared transaction.
	encoded := make([][]any, len(findings))
	campaigns, signatures, keys := []string{}, []string{}, []string{}
	seen := make(map[string]bool, len(findings))
	bytes := 0
	for i, f := range findings {
		key := f.CampaignID + ":" + f.Signature
		if seen[key] {
			results[i] = model.ErrDuplicateFinding
			continue
		}
		args, err := findingInsertArgs(f)
		if err != nil {
			results[i] = errors.Join(model.ErrFindingRejected, err)
			continue
		}
		// Count all variable-length argument data, including mutation metadata.
		for _, arg := range args {
			switch v := arg.(type) {
			case string:
				bytes += len(v)
			case []byte:
				bytes += len(v)
			case sql.NullString:
				bytes += len(v.String)
			case pq.StringArray:
				for _, item := range v {
					bytes += len(item)
				}
			}
		}
		bytes += len(artifacts[i].FilePath) + len(artifacts[i].ID)
		if bytes > maxFindingBatchBytes {
			return setError(fmt.Errorf("finding batch exceeds byte limit"))
		}
		seen[key], encoded[i] = true, args
		campaigns = append(campaigns, f.CampaignID)
		signatures = append(signatures, f.Signature)
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return results
	}

	// Order actual lock hashes, including collisions, to avoid batch deadlocks.
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return setError(err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(key) FROM
(SELECT DISTINCT hashtextextended(value,0) AS key FROM unnest($1::text[]) AS value ORDER BY key) ordered_keys`, pq.Array(keys))
	if err != nil {
		return setError(fmt.Errorf("lock finding batch: %w", err))
	}
	var existing []struct {
		CampaignID string `db:"campaign_id"`
		Signature  string `db:"signature"`
	}
	// This fresh READ COMMITTED snapshot follows every signature lock acquisition.
	err = tx.SelectContext(ctx, &existing, `SELECT f.campaign_id::text,f.signature FROM findings f
JOIN unnest($1::uuid[],$2::text[]) AS requested(campaign_id,signature)
ON f.campaign_id=requested.campaign_id AND f.signature=requested.signature`, pq.Array(campaigns), pq.Array(signatures))
	if err != nil {
		return setError(fmt.Errorf("check finding batch: %w", err))
	}
	clear(seen)
	for _, row := range existing {
		seen[row.CampaignID+":"+row.Signature] = true
	}

	// Use two bounded multi-row statements in the same transaction as receipts.
	var findingSQL, artifactSQL strings.Builder
	findingSQL.WriteString(`INSERT INTO findings(id,campaign_id,type,status,signature,created_at,method,endpoint,details,seed_recording_id,minimized,mutation_type,mutation_payload,mutation_ops,regex_patterns,severity,owasp_category,reproducibility,llm_analysis,confirmed_at) VALUES `)
	artifactSQL.WriteString(`INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes,state) VALUES `)
	findingArgs, artifactArgs := []any{}, []any{}
	counts := make(map[string]int)
	for i, f := range findings {
		if results[i] != nil {
			continue
		}
		if seen[f.CampaignID+":"+f.Signature] {
			results[i] = model.ErrDuplicateFinding
			continue
		}
		if len(findingArgs) > 0 {
			findingSQL.WriteByte(',')
			artifactSQL.WriteByte(',')
		}
		start := len(findingArgs)
		findingSQL.WriteByte('(')
		for n := range encoded[i] {
			if n > 0 {
				findingSQL.WriteByte(',')
			}
			fmt.Fprintf(&findingSQL, "$%d", start+n+1)
		}
		fmt.Fprintf(&findingSQL, ",CASE WHEN $%d='CONFIRMED' THEN NOW() END)", start+4)
		findingArgs = append(findingArgs, encoded[i]...)
		start = len(artifactArgs)
		fmt.Fprintf(&artifactSQL, "($%d,$%d,$%d,$%d,0,'PENDING')", start+1, start+2, start+3, start+4)
		a := artifacts[i]
		artifactArgs = append(artifactArgs, a.ID, f.ID, a.FilePath, a.CreatedAt)
		counts[f.CampaignID]++
	}
	if len(findingArgs) == 0 {
		return results
	}
	if _, err := tx.ExecContext(ctx, findingSQL.String(), findingArgs...); err != nil {
		return setError(fmt.Errorf("insert finding batch: %w", err))
	}
	if _, err := tx.ExecContext(ctx, artifactSQL.String(), artifactArgs...); err != nil {
		return setError(fmt.Errorf("insert pending artifact batch: %w", err))
	}
	// Counters and run projections share the finding/receipt commit.
	if err := incrementFindingCounts(ctx, tx, counts); err != nil {
		return setError(err)
	}
	// Never retry a commit error: the caller must not repeat an uncertain effect.
	commitStarted = true
	if err := tx.Commit(); err != nil {
		return setError(fmt.Errorf("commit finding batch: %w", err))
	}
	return results
}

// Share the exact field mapping between single and batched inserts.
func findingInsertArgs(f model.Finding) ([]any, error) {
	detailsJSON, err := json.Marshal(f.Details)
	if err != nil {
		return nil, fmt.Errorf("marshal details: %w", err)
	}

	var llmAnalysisJSON []byte
	if f.LLMAnalysis != nil {
		llmAnalysisJSON, err = json.Marshal(f.LLMAnalysis)
		if err != nil {
			return nil, fmt.Errorf("marshal llm_analysis: %w", err)
		}
	}

	var seedRec sql.NullString
	if f.SeedRecordingID != "" {
		seedRec = sql.NullString{String: f.SeedRecordingID, Valid: true}
	}

	var mutationType, mutationPayload sql.NullString
	if f.MutationType != "" {
		mutationType = sql.NullString{String: f.MutationType, Valid: true}
	}
	if f.MutationPayload != "" {
		mutationPayload = sql.NullString{String: f.MutationPayload, Valid: true}
	}

	var mutationOps, regexPatterns interface{}
	if len(f.MutationOps) > 0 {
		mutationOps = pq.StringArray(f.MutationOps)
	}
	if len(f.RegexPatterns) > 0 {
		regexPatterns = pq.StringArray(f.RegexPatterns)
	}

	return []any{f.ID, f.CampaignID, string(f.Type), string(f.Status), f.Signature,
		f.CreatedAt, f.Method, f.Endpoint, detailsJSON, seedRec, f.Minimized, mutationType, mutationPayload,
		mutationOps, regexPatterns, string(f.Severity), string(f.OWASPCategory), f.Reproducibility, llmAnalysisJSON}, nil
}

// Publication counts only newly inserted findings; retrying an identity never adds twice.
func incrementFindingCounts(ctx context.Context, tx *sqlx.Tx, counts map[string]int) error {
	ids := make([]string, 0, len(counts))
	for id := range counts {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE campaigns SET findings_total=findings_total+$1,updated_at=$2 WHERE id=$3`, counts[id], time.Now().UTC(), id); err != nil {
			return fmt.Errorf("publish finding counter: %w", err)
		}
	}
	return nil
}
