package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/jmoiron/sqlx"
)

func autopilotSnapshotValid(in contract.Snapshot) bool {
	if !autopilotID(in.ID) || !autopilotID(in.TaskID) || len(in.Kind) == 0 || len(in.Kind) > 64 ||
		len(in.Content) > contract.MaxSnapshotBytes || !in.Available || in.ExpiresAt.IsZero() {
		return false
	}
	sum := sha256.Sum256(in.Content)
	return in.SHA256 == hex.EncodeToString(sum[:])
}

func readAutopilotSnapshot(ctx context.Context, q sqlx.QueryerContext, task, id string) (*contract.Snapshot, error) {
	var in contract.Snapshot
	err := q.QueryRowxContext(ctx, `SELECT id,task_id,kind,sha256,content,expires_at,available FROM autopilot_snapshots WHERE id=$1 AND task_id=$2`, id, task).
		Scan(&in.ID, &in.TaskID, &in.Kind, &in.SHA256, &in.Content, &in.ExpiresAt, &in.Available)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	return &in, err
}

func autopilotReportSourceSnapshot(in contract.Snapshot) bool {
	var source struct {
		SchemaVersion int    `json:"schema_version"`
		Kind          string `json:"kind"`
		TaskID        string `json:"task_id"`
		SourceRef     string `json:"source_ref"`
	}
	return json.Unmarshal(in.Content, &source) == nil && source.SchemaVersion == 1 && source.Kind == "task_report_source" && source.TaskID == in.TaskID && source.SourceRef == in.ID
}

func autopilotSealedReportSnapshot(d contract.Document, in contract.Snapshot) bool {
	return in.Kind == "task_report" && d.ReportSeal != nil && in.ID == d.ReportSeal.ReportRef &&
		len(in.Content) <= contract.MaxTaskReportBytes && bytes.Equal(in.Content, d.ReportSeal.Body)
}

// PutSnapshot publishes exact bytes once under the task's current epoch. An
// identical retry preserves its original expiry, including a prior tombstone.
func (s *AutopilotStore) PutSnapshot(ctx context.Context, in contract.Snapshot, epoch string) (storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	in.ExpiresAt = in.ExpiresAt.Round(time.Microsecond).UTC()
	if !autopilotSnapshotValid(in) || epoch == "" {
		return contract.ErrInvalid
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	v, err := autopilotLockTask(ctx, tx, in.TaskID)
	if err != nil {
		return err
	}
	if v.Document.Task.Epoch != epoch {
		return contract.ErrOwnership
	}
	old, err := readAutopilotSnapshot(ctx, tx, in.TaskID, in.ID)
	if err == nil {
		// Content digest and metadata remain authoritative after expiry; stale
		// source bytes cannot resurrect or extend the retained version.
		if old.Kind != in.Kind || old.SHA256 != in.SHA256 || !old.ExpiresAt.Equal(in.ExpiresAt) {
			return contract.ErrConflict
		}
		return nil
	}
	if !errors.Is(err, contract.ErrNotFound) {
		return err
	}
	sealedReport := autopilotSealedReportSnapshot(v.Document, in)
	if in.Kind == "task_report" && !sealedReport {
		return contract.ErrConflict
	}
	if v.Document.ReportSeal != nil && !sealedReport {
		return contract.ErrConflict
	}
	if v.StopRequested && !sealedReport && (in.Kind != "report" || !autopilotReportSourceSnapshot(in)) {
		return contract.ErrStopped
	}
	if v.Document.Task.State.Terminal() && !sealedReport {
		return contract.ErrConflict
	}
	var count, ordinary, sources, reports int
	if err = tx.QueryRowxContext(ctx, `SELECT count(*),
 count(*) FILTER (WHERE kind NOT IN ('report','task_report')),
 count(*) FILTER (WHERE kind='report'),count(*) FILTER (WHERE kind='task_report')
 FROM autopilot_snapshots WHERE task_id=$1`, in.TaskID).Scan(&count, &ordinary, &sources, &reports); err != nil {
		return err
	}
	if count >= contract.MaxSnapshots || in.Kind == "report" && sources >= contract.MaxReportVersions ||
		in.Kind == "task_report" && reports >= contract.MaxReportVersions ||
		in.Kind != "report" && in.Kind != "task_report" && ordinary >= contract.MaxOrdinarySnapshots {
		return contract.ErrLimit
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO autopilot_snapshots(id,task_id,kind,sha256,content,expires_at,available) VALUES($1,$2,$3,$4,$5,$6,TRUE)`, in.ID, in.TaskID, in.Kind, in.SHA256, in.Content, in.ExpiresAt)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *AutopilotStore) GetSnapshot(ctx context.Context, task, id string) (_ *contract.Snapshot, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(task) || !autopilotID(id) {
		return nil, contract.ErrInvalid
	}
	// Expired content is never delivered even before explicit compaction. Read
	// only the bounded identity/digest tombstone when payload is unavailable.
	var in contract.Snapshot
	err := s.db.QueryRowContext(ctx, `SELECT id,task_id,kind,sha256,
 CASE WHEN available AND expires_at>statement_timestamp() THEN content ELSE ''::bytea END,
 expires_at,available AND expires_at>statement_timestamp()
 FROM autopilot_snapshots WHERE id=$1 AND task_id=$2`, id, task).
		Scan(&in.ID, &in.TaskID, &in.Kind, &in.SHA256, &in.Content, &in.ExpiresAt, &in.Available)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if in.Available {
		sum := sha256.Sum256(in.Content)
		if hex.EncodeToString(sum[:]) != in.SHA256 {
			return nil, contract.ErrConflict
		}
	}
	return &in, nil
}

func autopilotUnresolved(d contract.Document) bool {
	for _, step := range d.FuzzerSteps {
		if step.ObservationPending {
			return true
		}
	}
	for _, turn := range d.PlannerTurns {
		if turn.Status == "running" {
			return true
		}
	}
	for _, a := range d.Actions {
		if a.Status == "accepted" || a.Status == "running" || a.Status == "unknown" {
			return true
		}
	}
	for _, r := range d.Resources {
		if r.Status != "terminal" {
			return true
		}
	}
	return false
}

// Compact only expires payload bytes of fully reconciled terminal tasks.
// Identity, digest, receipts, accepted actions and immutable results survive.
// Explicit maintenance bounds work per call; retrying continues safely.
func (s *AutopilotStore) Compact(ctx context.Context, before time.Time, limit int) (_ int, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if before.IsZero() || limit < 1 || limit > maintenanceBatchRows {
		return 0, contract.ErrInvalid
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// Candidate selection is bounded by both row count and bytes. Active tasks
	// are filtered in SQL before a large history can dominate each scan.
	var candidates []struct {
		ID     string `db:"id"`
		TaskID string `db:"task_id"`
		Bytes  int64  `db:"bytes"`
	}
	err = tx.SelectContext(ctx, &candidates, `SELECT s.id,s.task_id,octet_length(s.content) AS bytes
 FROM autopilot_snapshots s JOIN autopilot_tasks t ON t.id=s.task_id
 WHERE s.available AND s.expires_at<$1 AND s.expires_at<statement_timestamp()
 AND t.document->'task'->>'state' IN ('completed','partial','failed','cancelled','interrupted')
	AND NOT EXISTS(SELECT 1 FROM jsonb_each(t.document->'actions') a WHERE a.value->>'status' IN ('accepted','running','unknown'))
	AND NOT EXISTS(SELECT 1 FROM jsonb_each(t.document->'resources') r WHERE r.value->>'status'<>'terminal')
	AND NOT EXISTS(SELECT 1 FROM jsonb_each(t.document->'planner_turns') p WHERE p.value->>'status'='running')
	AND NOT EXISTS(SELECT 1 FROM jsonb_each(t.document->'fuzzer_steps') f WHERE f.value->>'observation_pending'='true')
	AND NOT EXISTS(SELECT 1 FROM autopilot_budget_permits p WHERE p.task_id=t.id AND p.document->'permit'->>'Status' IN ('reserved','unknown'))
	AND NOT EXISTS(SELECT 1 FROM autopilot_reproduction_attempts a WHERE a.task_id=t.id AND a.state IN ('reserved','running','unknown'))
 ORDER BY s.expires_at,s.id LIMIT $2`, before, limit)
	if err != nil {
		return 0, err
	}
	changed, bytes := 0, int64(0)
	for _, candidate := range candidates {
		if changed > 0 && bytes+candidate.Bytes > maintenanceBatchBytes {
			break
		}
		v, err := autopilotLockTask(ctx, tx, candidate.TaskID)
		if err != nil {
			return 0, err
		}
		if !v.Document.Task.State.Terminal() || autopilotUnresolved(v.Document) {
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE autopilot_snapshots SET content=''::bytea,available=FALSE WHERE id=$1 AND available`, candidate.ID); err != nil {
			return 0, err
		}
		changed++
		bytes += candidate.Bytes
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return changed, nil
}
