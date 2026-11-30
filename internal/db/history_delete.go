package db

import (
	"context"
	"database/sql"
	"errors"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

var (
	ErrHistoryNotFound  = errors.New("history selection not found")
	ErrHistoryActiveRun = errors.New("active run must be stopped or recovered before deletion")
	ErrCleanupPending   = errors.New("finish pending artifact cleanup before another deletion")
	ErrCleanupRoot      = errors.New("pending cleanup requires the original artifact directory")
)

// Exactly one explicit identity is required; an empty selection never means all.
type HistorySelection struct {
	CampaignID string `json:"campaign_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
}

func (s HistorySelection) Validate() error {
	if (s.CampaignID == "") == (s.RunID == "") {
		return errors.New("choose exactly one campaign or run")
	}
	id := s.CampaignID
	if id == "" {
		id = s.RunID
	}
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id {
		return errors.New("a canonical UUID is required")
	}
	return nil
}

type HistoryDeletion struct {
	Selection        HistorySelection `json:"selection"`
	Campaigns        int64            `json:"campaigns"`
	Runs             int64            `json:"runs"`
	Findings         int64            `json:"findings"`
	Artifacts        int64            `json:"artifacts"`
	PendingArtifacts int64            `json:"pending_artifacts"`
	Applied          bool             `json:"applied"`
}

// Share the runtime's ownership lock with offline maintenance transactions.
func lockHistoryMaintenance(ctx context.Context, tx *sqlx.Tx) error {
	var acquired bool
	if err := tx.GetContext(ctx, &acquired, "SELECT pg_try_advisory_xact_lock($1)", runtimeOwnershipLock); err != nil {
		return err
	}
	if !acquired {
		return ErrRuntimeOwned
	}
	return nil
}

// DeleteHistory atomically removes selected SQL data and queues its file cleanup.
// Run-only deletion forgets that run's history while retaining deduplicated
// findings, evidence and the measured totals of surviving runs.
func (d *Database) DeleteHistory(ctx context.Context, selection HistorySelection, dir string, apply bool) (_ *HistoryDeletion, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := selection.Validate(); err != nil {
		return nil, err
	}
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockHistoryMaintenance(ctx, tx); err != nil {
		return nil, err
	}
	// Match trigger lock order before any selected row can be changed.
	if _, err := tx.ExecContext(ctx, "SELECT id FROM storage_budget WHERE id FOR UPDATE"); err != nil {
		return nil, err
	}
	result := &HistoryDeletion{Selection: selection}
	if err := tx.GetContext(ctx, &result.PendingArtifacts, "SELECT count(*) FROM history_artifact_deletions"); err != nil {
		return nil, err
	}
	if apply && result.PendingArtifacts != 0 {
		return nil, ErrCleanupPending
	}
	if selection.RunID != "" {
		var status model.CampaignStatus
		err := tx.GetContext(ctx, &status, "SELECT status FROM campaign_runs WHERE id=$1 FOR UPDATE", selection.RunID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrHistoryNotFound
		}
		if err != nil {
			return nil, err
		}
		if !status.Terminal() {
			return nil, ErrHistoryActiveRun
		}
		result.Runs = 1
		if apply {
			if _, err := tx.ExecContext(ctx, "DELETE FROM campaign_runs WHERE id=$1", selection.RunID); err != nil {
				return nil, err
			}
		}
	} else {
		var id string
		err := tx.GetContext(ctx, &id, "SELECT id FROM campaigns WHERE id=$1 FOR UPDATE", selection.CampaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrHistoryNotFound
		}
		if err != nil {
			return nil, err
		}
		result.Campaigns = 1
		for _, count := range []struct {
			query string
			value *int64
		}{
			{"SELECT count(*) FROM campaign_runs WHERE campaign_id=$1", &result.Runs},
			{"SELECT count(*) FROM findings WHERE campaign_id=$1", &result.Findings},
			{"SELECT count(*) FROM artifacts a JOIN findings f ON f.id=a.finding_id WHERE f.campaign_id=$1", &result.Artifacts},
		} {
			if err := tx.GetContext(ctx, count.value, count.query, id); err != nil {
				return nil, err
			}
		}
		// Refuse forged/shared file locations before deleting any research data.
		var invalid bool
		if err := tx.GetContext(ctx, &invalid, `SELECT EXISTS(SELECT 1 FROM artifacts a JOIN findings f ON f.id=a.finding_id
 WHERE f.campaign_id=$1 AND a.file_path<>f.campaign_id::text||'/'||f.id::text||'.json')`, id); err != nil {
			return nil, err
		}
		if invalid {
			return nil, errors.New("history contains an unsupported evidence location")
		}
		if apply {
			if err := deleteCampaignHistory(ctx, tx, id, dir, result); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	result.Applied = apply
	return result, nil
}

func deleteCampaignHistory(ctx context.Context, tx *sqlx.Tx, id, dir string, result *HistoryDeletion) error {
	if result.Findings > 0 {
		root, err := artifactio.DeletionRoot(dir)
		if err != nil {
			return err
		}
		// Legacy files may predate artifact receipts; canonical identities still
		// allow safe cleanup without scanning or trusting arbitrary stored paths.
		_, err = tx.ExecContext(ctx, `INSERT INTO history_artifact_deletions(finding_id,campaign_id,artifact_root)
 SELECT id,campaign_id,$2 FROM findings WHERE campaign_id=$1`, id, root)
		if err != nil {
			return err
		}
		if err := tx.GetContext(ctx, &result.PendingArtifacts, "SELECT count(*) FROM history_artifact_deletions"); err != nil {
			return err
		}
	}
	// Preserve idempotency keys and outcomes, but discard result previews for
	// removed resources before cascading their analysis and report histories.
	_, err := tx.ExecContext(ctx, `UPDATE operation_requests SET result='null',
 status=CASE WHEN status IN ('QUEUED','RUNNING') THEN 'INTERRUPTED' ELSE status END,
 error_code=CASE WHEN status IN ('QUEUED','RUNNING') THEN 'TARGET_DELETED' ELSE error_code END
 WHERE resource_id IN (
 SELECT ($1::uuid)::text UNION ALL SELECT id::text FROM findings WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM campaign_runs WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM analysis_jobs WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM finding_analysis_runs WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM llm_reports WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM response_cluster_runs WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM ml_triage_models WHERE campaign_id=$1
 UNION ALL SELECT id::text FROM ml_triage_runs WHERE campaign_id=$1)`, id)
	if err != nil {
		return err
	}
	// Artifact FKs (or the partition identity registry) remove receipts together
	// with findings; all campaign-owned histories then cascade in the same tx.
	if _, err := tx.ExecContext(ctx, "DELETE FROM findings WHERE campaign_id=$1", id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM campaigns WHERE id=$1", id)
	return err
}
