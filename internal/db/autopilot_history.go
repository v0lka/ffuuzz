package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"ffuuzz/internal/autopilot/contract"
)

var ErrTaskHistoryUnsettled = errors.New("task history is not fully settled and published")
var ErrTaskHistorySchema = errors.New("task history requires storage migration 049")

type TaskHistoryFreeze struct {
	TaskID          string `json:"task_id"`
	Frozen          bool   `json:"frozen"`
	Applied         bool   `json:"applied"`
	ReleasableBytes int64  `json:"releasable_logical_bytes"`
	ReleasedBytes   int64  `json:"released_logical_bytes"`
}

// Explicit offline maintenance freezes one exact identity, never all terminal tasks.
func (d *Database) FreezeAutopilotHistory(ctx context.Context, id string, apply bool) (_ *TaskHistoryFreeze, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(id) {
		return nil, contract.ErrInvalid
	}
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockHistoryMaintenance(ctx, tx); err != nil {
		return nil, err
	}
	// Maintenance opens existing storage without migrations. Never claim that
	// padding was released unless the immutable-history schema has been installed.
	var schemaReady bool
	if err = tx.GetContext(ctx, &schemaReady, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version>=49 AND NOT dirty)`); err != nil {
		return nil, err
	}
	if !schemaReady {
		return nil, ErrTaskHistorySchema
	}
	if _, err = tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return nil, err
	}
	view, err := autopilotLockTask(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	result := &TaskHistoryFreeze{TaskID: id}
	if err = tx.GetContext(ctx, &result.Frozen, `SELECT COALESCE(document->>'history_frozen'='true',FALSE) FROM autopilot_tasks WHERE id=$1`, id); err != nil {
		return nil, err
	}
	if !result.Frozen {
		doc := view.Document
		if !doc.Task.State.Terminal() || autopilotUnresolved(doc) || doc.ReportSeal == nil || doc.Task.ReportRef != doc.ReportSeal.ReportRef {
			return nil, ErrTaskHistoryUnsettled
		}
		for _, delegation := range doc.Delegations {
			if delegation.Status == "running" || delegation.CleanupPending {
				return nil, ErrTaskHistoryUnsettled
			}
		}
		outstanding, err := autopilotOutstandingBudget(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if outstanding {
			return nil, ErrTaskHistoryUnsettled
		}
		outstanding, err = autopilotOutstandingAttempts(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if outstanding {
			return nil, ErrTaskHistoryUnsettled
		}
		var published bool
		if err = tx.GetContext(ctx, &published, `SELECT EXISTS(SELECT 1 FROM autopilot_snapshots WHERE task_id=$1 AND id=$2 AND kind='task_report' AND sha256=$3)`, id, doc.ReportSeal.ReportRef, reportBodyDigest(doc.ReportSeal.Body)); err != nil {
			return nil, err
		}
		if !published {
			return nil, ErrTaskHistoryUnsettled
		}
		if err = tx.GetContext(ctx, &result.ReleasableBytes, `SELECT ffuuzz_payload_size(to_jsonb(t))-
 ffuuzz_payload_size((to_jsonb(t)-'storage_reserve')||jsonb_build_object(
 'document',jsonb_set(document,'{history_frozen}','true'),'storage_reserve',''))
 FROM autopilot_tasks t WHERE id=$1`, id); err != nil {
			return nil, err
		}
		if result.ReleasableBytes <= 0 {
			return nil, contract.ErrLimit
		}
		if apply {
			// Identity/revision/receipts/seal remain byte-for-byte JSON values; only this private marker is added.
			if _, err = tx.ExecContext(ctx, `UPDATE autopilot_tasks SET document=jsonb_set(document,'{history_frozen}','true') WHERE id=$1`, id); err != nil {
				return nil, err
			}
			result.Frozen = true
			result.ReleasedBytes = result.ReleasableBytes
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	result.Applied = apply
	return result, nil
}

// Compare a published immutable report without exposing its private body.
func reportBodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
