package db

import (
	"context"
	"path/filepath"

	"ffuuzz/internal/artifactio"
)

// CollectArtifactDeletions drains committed receipts in bounded transactions.
// It is safe to retry after unlink, fsync, SQL or process failure.
func (d *Database) CollectArtifactDeletions(ctx context.Context, dir string) (int64, error) {
	var total int64
	for {
		n, err := d.collectArtifactDeletionBatch(ctx, dir)
		if err != nil {
			return total, err
		}
		total += n
		if n == 0 {
			return total, nil
		}
	}
}

func (d *Database) collectArtifactDeletionBatch(ctx context.Context, dir string) (_ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if d.generation == 0 {
		if err := lockHistoryMaintenance(ctx, tx); err != nil {
			return 0, err
		}
	} else {
		// A takeover cannot publish a new generation while this batch unlinks.
		var generation int64
		if err := tx.GetContext(ctx, &generation, "SELECT generation FROM runtime_owner WHERE id FOR SHARE"); err != nil {
			return 0, err
		}
		if generation != d.generation {
			return 0, ErrRuntimeOwnershipLost
		}
		if err := d.CheckOwnership(ctx); err != nil {
			return 0, err
		}
	}
	var rows []struct {
		Finding  string `db:"finding_id"`
		Campaign string `db:"campaign_id"`
		Root     string `db:"artifact_root"`
	}
	if err := tx.SelectContext(ctx, &rows, `SELECT finding_id,campaign_id,artifact_root FROM history_artifact_deletions ORDER BY finding_id LIMIT 100 FOR UPDATE`); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, tx.Commit()
	}
	root, err := artifactio.DeletionRoot(dir)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if row.Root != root || !filepath.IsAbs(row.Root) {
			return 0, ErrCleanupRoot
		}
		if err := artifactio.RemoveEvidence(ctx, root, row.Campaign, row.Finding); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM history_artifact_deletions WHERE finding_id=$1", row.Finding); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(rows)), nil
}
