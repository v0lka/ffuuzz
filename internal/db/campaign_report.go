package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// A fixed projection bounds text before it crosses the database boundary.
const campaignReportInfoQuery = `SELECT id, left(name,255) AS name, left(status,32) AS status,
 created_at, updated_at, started_at, finished_at, tests_done, findings_total, COALESCE(active_run_id::text,'') AS active_run_id,
 statement_timestamp() AS as_of FROM campaigns WHERE id=$1`

// Latest means latest receipt, even when an older artifact was READY.
// Oversized endpoints use a marker: clipping could turn userinfo into a hostname.
const campaignReportFindingsQuery = `SELECT f.id, COALESCE(f.run_id::text,'') AS run_id, left(f.type,64) AS type,
 left(f.status,32) AS status, left(f.severity,32) AS severity, f.created_at,
 left(f.method,32) AS method,
 CASE WHEN length(f.endpoint)>2048 THEN '[redacted endpoint]' ELSE f.endpoint END AS endpoint,
 left(COALESCE(f.reproduce_status,'PENDING'),32) AS reproduce_status,
 COALESCE(f.reproduce_runs,0) AS reproduce_runs, f.reproducibility, f.minimized,
 COALESCE(a.id::text,'') AS artifact_id, COALESCE(a.state,'MISSING') AS evidence_state,
 (length(f.endpoint)>2048 OR length(f.method)>32 OR length(f.type)>64
 OR length(f.status)>32 OR length(f.severity)>32
 OR length(COALESCE(f.reproduce_status,''))>32) AS metadata_truncated,
 CASE WHEN f.type IN ('ISOLATION_FOREST_ANOMALY','EMBEDDING_ANOMALY')
 AND jsonb_typeof(f.details->'ml')='object'
 AND octet_length((f.details->'ml')::text)<=4096
 THEN f.details->'ml' ELSE NULL END AS ml_score_json
 FROM findings f LEFT JOIN LATERAL
 (SELECT id,state FROM artifacts WHERE finding_id=f.id ORDER BY created_at DESC,id DESC LIMIT 1) a ON true
 WHERE f.campaign_id=$1 ORDER BY f.created_at,f.id LIMIT $2`

// CampaignReportSnapshot reads campaign counters and every finding from one snapshot.
func (s *CampaignStore) CampaignReportSnapshot(ctx context.Context, id string) (_ *model.CampaignReportSnapshot, storageErr error) {
	defer normalizeStorageError(&storageErr)
	return s.campaignReportSnapshot(ctx, id, nil, model.MaxReportFindings)
}

// Explicit LLM selections never require loading unrelated campaign findings.
func (s *CampaignStore) LLMReportSnapshot(ctx context.Context, id string, ids []string) (_ *model.CampaignReportSnapshot, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(ids) > 100 {
		return nil, model.ErrReportLimit
	}
	return s.campaignReportSnapshot(ctx, id, ids, 100)
}

func (s *CampaignStore) campaignReportSnapshot(ctx context.Context, id string, ids []string, maximum int) (*model.CampaignReportSnapshot, error) {
	// Read-only repeatable read keeps concurrent publications out of subsequent reads.
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // A committed transaction is already closed.
	var row struct {
		model.CampaignReportInfo
		AsOf time.Time `db:"as_of"`
	}
	if err := tx.GetContext(ctx, &row, campaignReportInfoQuery, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	out := &model.CampaignReportSnapshot{AsOf: row.AsOf, Campaign: row.CampaignReportInfo, Findings: []model.CampaignReportFinding{}}
	if out.Campaign.ActiveRunID != "" {
		var raw []byte
		if err := tx.GetContext(ctx, &raw, `SELECT build_info FROM campaign_runs WHERE id=$1`, out.Campaign.ActiveRunID); err != nil {
			return nil, err
		}
		var build *model.BuildInfo
		if err := json.Unmarshal(raw, &build); err != nil {
			return nil, err
		}
		out.Build = model.CopyBuildInfo(build)
	}
	query := campaignReportFindingsQuery
	args := []any{id, maximum + 1}
	if len(ids) > 0 {
		query = strings.Replace(query, "WHERE f.campaign_id=$1 ORDER BY", "WHERE f.campaign_id=$1 AND f.id=ANY($3::uuid[]) ORDER BY", 1)
		args = append(args, pq.Array(ids))
	}
	rows, err := tx.QueryxContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Rows.Err below reports read failures.
	bytesRead := 0
	for rows.Next() {
		// Reject the whole report when a count or byte budget is exhausted.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out.Findings) == maximum {
			return nil, model.ErrReportLimit
		}
		var row struct {
			model.CampaignReportFinding
			MLScoreJSON []byte `db:"ml_score_json"`
		}
		if err := rows.StructScan(&row); err != nil {
			return nil, err
		}
		f := row.CampaignReportFinding
		var score model.MLScore
		if len(row.MLScoreJSON) <= 4096 && json.Unmarshal(row.MLScoreJSON, &score) == nil {
			f.MLScore = model.SafeMLScore(&score)
		}
		data, err := json.Marshal(f)
		if err != nil {
			return nil, err
		}
		bytesRead += len(data)
		if bytesRead > model.MaxReportSnapshotBytes {
			return nil, model.ErrReportLimit
		}
		out.Findings = append(out.Findings, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}
