package db

import (
	"context"
	"database/sql"
	"errors"
	"ffuuzz/internal/model"
	"fmt"
	"time"
)

// Create inserts a new finding.
func (s *FindingStore) Create(ctx context.Context, f model.Finding) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	return s.create(ctx, f, nil)
}

// CreateWithArtifact commits the finding, its counter and pending evidence atomically.
func (s *FindingStore) CreateWithArtifact(ctx context.Context, f model.Finding, a model.Artifact) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	return s.create(ctx, f, &a)
}

func (s *FindingStore) create(ctx context.Context, f model.Finding, artifact *model.Artifact) (resultErr error) {
	commitStarted := false
	// Before COMMIT, rollback guarantees that no finding/receipt pair was published.
	defer func() {
		if resultErr != nil && !commitStarted && !errors.Is(resultErr, model.ErrDuplicateFinding) {
			resultErr = errors.Join(model.ErrFindingRejected, resultErr)
		}
	}()
	// Encode before opening a transaction so invalid JSON holds no database lock.
	args, err := findingInsertArgs(f)
	if err != nil {
		return err
	}

	// Serialize signature checks across workers/processes without deleting or
	// rewriting historical duplicates. READ COMMITTED gives the check a fresh
	// snapshot after a competing transaction releases the advisory lock.
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin finding insert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", f.CampaignID+":"+f.Signature); err != nil {
		return fmt.Errorf("lock finding signature: %w", err)
	}
	var exists bool
	if err := tx.GetContext(ctx, &exists, "SELECT EXISTS(SELECT 1 FROM findings WHERE campaign_id = $1 AND signature = $2)", f.CampaignID, f.Signature); err != nil {
		return fmt.Errorf("check finding signature: %w", err)
	}
	if exists {
		return model.ErrDuplicateFinding
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO findings (id, campaign_id, type, status, signature, created_at, method, endpoint, details, seed_recording_id, minimized, mutation_type, mutation_payload, mutation_ops, regex_patterns, severity, owasp_category, reproducibility, llm_analysis, confirmed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,CASE WHEN $4 = 'CONFIRMED' THEN NOW() END)`,
		args...,
	)
	if err != nil {
		return fmt.Errorf("insert finding: %w", err)
	}
	if artifact != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes,state) VALUES($1,$2,$3,$4,0,'PENDING')`, artifact.ID, f.ID, artifact.FilePath, artifact.CreatedAt); err != nil {
			return err
		}
		if err := incrementFindingCounts(ctx, tx, map[string]int{f.CampaignID: 1}); err != nil {
			return err
		}
	}
	commitStarted = true
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit finding: %w", err)
	}
	return nil
}

// UpdateStatus updates a finding's status and optionally confirmed_at.
func (s *FindingStore) UpdateStatus(ctx context.Context, id string, status model.FindingStatus) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if status == model.FindingConfirmed {
		now := time.Now().UTC()
		_, err := s.db.ExecContext(ctx,
			`UPDATE findings SET status = $1, confirmed_at = $2 WHERE id = $3`,
			string(status), now, id)
		if err != nil {
			return fmt.Errorf("update finding status: %w", err)
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE findings SET status = $1 WHERE id = $2`, string(status), id)
	if err != nil {
		return fmt.Errorf("update finding status: %w", err)
	}
	return nil
}

// UpdateLLMAnalysis persists LLM analysis data for a finding.
func (s *FindingStore) UpdateLLMAnalysis(ctx context.Context, id string, analysisJSON []byte) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx,
		`UPDATE findings SET llm_analysis = $1 WHERE id = $2`,
		analysisJSON, id)
	if err != nil {
		return fmt.Errorf("update llm analysis: %w", err)
	}
	return nil
}
