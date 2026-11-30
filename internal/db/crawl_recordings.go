package db

import (
	"context"
	"database/sql"
	"fmt"

	"ffuuzz/internal/model"
)

// AppendCrawlSession stores one explicit prefix + request scenario per capture.
// Endpoint catalogue grouping must never concatenate unrelated authentication flows.
func (s *RecordingStore) AppendCrawlSession(ctx context.Context, jobID string, sess model.RecordingSession) (_ string, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(sess.Entries) == 0 {
		return "", fmt.Errorf("empty crawl recording")
	}
	sess.Kind = model.RecordingScenario
	sess.Source = "crawl"
	// A single commit publishes both the traffic and the crawl that captured it.
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.upsertRecording(ctx, tx, sess); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE recordings SET crawl_job_id=$2 WHERE id=$1 AND (crawl_job_id IS NULL OR crawl_job_id=$2)`, sess.ID, jobID)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return "", fmt.Errorf("crawl recording identity mismatch")
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return sess.ID, nil
}
